// Package objstore mengimplementasikan provider untuk AWS S3 dan Cloudflare R2 (S3-compatible).
package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"vaultory/internal/storage"
)

type S3Config struct {
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Endpoint  string `json:"endpoint"` // kosong = AWS; isi untuk MinIO/Wasabi/dll
	Prefix    string `json:"prefix"`
	PathStyle bool   `json:"path_style"`
}

type R2Config struct {
	AccountID string `json:"account_id"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
}

type Provider struct {
	client   *s3.Client
	bucket   string
	prefix   string
	endpoint string
	partSize int64 // 0 = defaultPartSize; field ini ada agar tes dapat memakai part kecil
}

const (
	defaultPartSize = 16 << 20
	abortTimeout    = 30 * time.Second
)

var accountIDRe = regexp.MustCompile(`^[A-Za-z0-9]+$`)

func NewS3(c S3Config, sec storage.Secrets) (*Provider, error) {
	if c.Bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	if c.Region == "" && c.Endpoint == "" {
		return nil, errors.New("s3: region is required")
	}
	if c.Endpoint != "" {
		if err := validateEndpoint(c.Endpoint); err != nil {
			return nil, err
		}
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	return newProvider(region, c.Endpoint, c.PathStyle, c.Bucket, c.Prefix, sec)
}

// validateEndpoint menerima hanya URL http(s) polos (host[:port][/path]) tanpa kredensial,
// karakter kontrol, query, atau fragment. http diizinkan untuk server lokal (MinIO).
func validateEndpoint(raw string) error {
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c <= 0x20 || c == 0x7f {
			return errors.New("s3: endpoint contains invalid characters")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("s3: endpoint must be an http(s) URL")
	}
	if u.User != nil {
		return errors.New("s3: endpoint must not contain credentials")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("s3: endpoint must not contain query or fragment")
	}
	return nil
}

func NewR2(c R2Config, sec storage.Secrets) (*Provider, error) {
	if !accountIDRe.MatchString(c.AccountID) {
		return nil, errors.New("r2: account_id is required and must be alphanumeric")
	}
	if c.Bucket == "" {
		return nil, errors.New("r2: bucket is required")
	}
	return newProvider("auto", fmt.Sprintf("https://%s.r2.cloudflarestorage.com", c.AccountID), true, c.Bucket, c.Prefix, sec)
}

func newProvider(region, endpoint string, pathStyle bool, bucket, prefix string, sec storage.Secrets) (*Provider, error) {
	// Endpoint kustom (MinIO, R2, host loopback, dll.) selalu memakai path-style: virtual-host butuh DNS wildcard.
	if endpoint != "" {
		pathStyle = true
	}
	if sec.AccessKey == "" || sec.SecretKey == "" {
		return nil, errors.New("access key and secret key are required")
	}
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("invalid prefix: %w", err)
	}
	httpClient := &http.Client{Transport: &http.Transport{
		// Proxy sengaja nil: SafeDialer hanya efektif bila dial langsung ke tujuan. TLS verify tidak pernah dimatikan.
		Proxy:                 nil,
		DialContext:           storage.SafeDialer(15 * time.Second).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}}
	cfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(sec.AccessKey, sec.SecretKey, ""),
		HTTPClient:  httpClient,
		// R2/MinIO menolak checksum tambahan yang dikirim SDK terbaru secara default.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = pathStyle
	})
	return &Provider{client: client, bucket: bucket, prefix: pre, endpoint: endpoint}, nil
}

func (p *Provider) fullKey(key string) string { return storage.JoinKey(p.prefix, key) }

func (p *Provider) stripPrefix(full string) string {
	if p.prefix == "" {
		return full
	}
	return strings.TrimPrefix(full, p.prefix+"/")
}

func isNotFound(err error) bool {
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var nk *types.NoSuchKey
	if errors.As(err, &nk) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NotFound", "NoSuchKey", "404":
			return true
		}
	}
	return false
}

func (p *Provider) Test(ctx context.Context) error {
	_, err := p.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(p.bucket)})
	if err != nil {
		return fmt.Errorf("cannot access bucket %q: %w", p.bucket, err)
	}
	return nil
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	k, err := storage.CleanKey(key)
	if err != nil {
		return err
	}
	partSize := p.partSize
	if partSize == 0 {
		partSize = defaultPartSize
	}
	// LeavePartsOnError: abort bawaan SDK memakai ctx upload, sehingga gagal saat dibatalkan dan
	// multipart upload yatim tertinggal di server. Abort dilakukan sendiri di bawah dengan ctx terpisah.
	up := manager.NewUploader(p.client, func(u *manager.Uploader) {
		u.PartSize = partSize
		u.Concurrency = 3
		u.LeavePartsOnError = true
	})
	body := &countingReader{r: storage.CtxReader(ctx, r), size: size}
	fullKey := p.fullKey(k)
	_, err = up.Upload(ctx, &s3.PutObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(fullKey),
		Body:   body,
	})
	if err != nil {
		var mf manager.MultiUploadFailure
		if errors.As(err, &mf) && mf.UploadID() != "" {
			p.abortMultipart(ctx, fullKey, mf.UploadID())
		}
		return err
	}
	if size >= 0 && body.n != size {
		p.cleanupObject(ctx, fullKey)
		return fmt.Errorf("objstore: size mismatch: uploaded %d bytes, expected %d", body.n, size)
	}
	return nil
}

// abortMultipart membatalkan multipart upload dengan ctx yang tidak ikut dibatalkan (best-effort).
func (p *Provider) abortMultipart(ctx context.Context, fullKey, uploadID string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	_, _ = p.client.AbortMultipartUpload(actx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(p.bucket), Key: aws.String(fullKey), UploadId: aws.String(uploadID),
	})
}

// cleanupObject menghapus objek yang sudah terunggah tetapi tidak valid (best-effort).
func (p *Provider) cleanupObject(ctx context.Context, fullKey string) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	_, _ = p.client.DeleteObject(dctx, &s3.DeleteObjectInput{Bucket: aws.String(p.bucket), Key: aws.String(fullKey)})
}

// countingReader menghitung byte yang dibaca dan gagal lebih awal bila melebihi size (size < 0 = tanpa batas).
type countingReader struct {
	r    io.Reader
	size int64
	n    int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.size >= 0 && c.n > c.size {
		return n, fmt.Errorf("objstore: size mismatch: body exceeds expected %d bytes", c.size)
	}
	return n, err
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return storage.Object{}, err
	}
	out, err := p.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(p.bucket), Key: aws.String(p.fullKey(k))})
	if err != nil {
		if isNotFound(err) {
			return storage.Object{}, storage.ErrNotFound
		}
		return storage.Object{}, err
	}
	obj := storage.Object{Key: k, Size: aws.ToInt64(out.ContentLength)}
	if out.LastModified != nil {
		obj.ModTime = *out.LastModified
	}
	return obj, nil
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	k, err := storage.CleanKey(key)
	if err != nil {
		return err
	}
	_, err = p.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(p.bucket), Key: aws.String(p.fullKey(k))})
	if err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	full := p.fullKey(pre)
	if full != "" {
		full += "/"
	}
	var out []storage.Object
	pager := s3.NewListObjectsV2Paginator(p.client, &s3.ListObjectsV2Input{Bucket: aws.String(p.bucket), Prefix: aws.String(full)})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			obj := storage.Object{Key: p.stripPrefix(aws.ToString(o.Key)), Size: aws.ToInt64(o.Size)}
			if o.LastModified != nil {
				obj.ModTime = *o.LastModified
			}
			out = append(out, obj)
		}
	}
	return out, nil
}
