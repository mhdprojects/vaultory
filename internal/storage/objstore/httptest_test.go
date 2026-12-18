package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"vaultory/internal/storage"
)

const testPart = 5 << 20 // minimum part size yang diterima SDK

// fakeS3 adalah server S3 minimal path-style (bucket "b") yang merekam request.
type fakeS3 struct {
	mu       sync.Mutex
	reqs     []string // "METHOD path?query"
	failPart int      // nomor part yang dijawab 403 (0 = tidak ada)
	onPart   func(n int)
	pages    map[string]string // continuation token -> XML halaman
}

func (f *fakeS3) log(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI())
}

func (f *fakeS3) count(method, contains string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.reqs {
		if strings.HasPrefix(s, method+" ") && strings.Contains(s, contains) {
			n++
		}
	}
	return n
}

func s3Err(w http.ResponseWriter, code int, c string) {
	w.WriteHeader(code)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>x</Message></Error>`, c)
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.log(r)
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodHead:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && q.Get("list-type") == "2":
		page, ok := f.pages[q.Get("continuation-token")]
		if !ok {
			s3Err(w, 400, "BadToken")
			return
		}
		io.WriteString(w, page)
	case r.Method == http.MethodPost && q.Has("uploads"):
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>UP1</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPut && q.Has("partNumber"):
		io.Copy(io.Discard, r.Body)
		var n int
		fmt.Sscan(q.Get("partNumber"), &n)
		if f.onPart != nil {
			f.onPart(n)
		}
		if n == f.failPart {
			s3Err(w, 403, "AccessDenied")
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"etag%d"`, n))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><ETag>"done"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodPut:
		io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"single"`)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		s3Err(w, 400, "Unexpected")
	}
}

func newFake(t *testing.T) (*fakeS3, *Provider) {
	t.Helper()
	f := &fakeS3{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p, err := NewS3(S3Config{Region: "us-east-1", Bucket: "b", Endpoint: srv.URL}, keys())
	if err != nil {
		t.Fatal(err)
	}
	p.partSize = testPart
	return f, p
}

func TestStatNotFound(t *testing.T) {
	f, p := newFake(t)
	_, err := p.Stat(t.Context(), "missing.zip")
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if f.count("HEAD", "/b/missing.zip") != 1 {
		t.Fatalf("expected path-style HEAD /b/missing.zip, got %v", f.reqs)
	}
}

func TestListPagination(t *testing.T) {
	f, p := newFake(t)
	f.pages = map[string]string{
		"": `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name><IsTruncated>true</IsTruncated><NextContinuationToken>T2</NextContinuationToken>` +
			`<Contents><Key>a.zip</Key><Size>1</Size></Contents><Contents><Key>b.zip</Key><Size>2</Size></Contents></ListBucketResult>`,
		"T2": `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name><IsTruncated>false</IsTruncated>` +
			`<Contents><Key>c.zip</Key><Size>3</Size></Contents></ListBucketResult>`,
	}
	objs, err := p.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 3 || objs[0].Key != "a.zip" || objs[2].Key != "c.zip" || objs[2].Size != 3 {
		t.Fatalf("objs = %+v", objs)
	}
}

func bigBody() (*strings.Reader, int64) {
	s := strings.Repeat("x", 2*testPart+1024)
	return strings.NewReader(s), int64(len(s))
}

func TestFailedMultipartIsAborted(t *testing.T) {
	f, p := newFake(t)
	f.failPart = 2
	body, size := bigBody()
	if err := p.Upload(t.Context(), "big.zip", body, size); err == nil {
		t.Fatal("expected upload error")
	}
	if f.count("DELETE", "uploadId=UP1") != 1 {
		t.Fatalf("multipart upload was not aborted: %v", f.reqs)
	}
}

func TestCancelledMultipartIsAborted(t *testing.T) {
	f, p := newFake(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onPart = func(n int) {
		if n == 2 {
			cancel()
			time.Sleep(50 * time.Millisecond)
		}
	}
	body, size := bigBody()
	if err := p.Upload(ctx, "big.zip", body, size); err == nil {
		t.Fatal("expected upload error")
	}
	if f.count("DELETE", "uploadId=UP1") != 1 {
		t.Fatalf("multipart upload was not aborted after cancel: %v", f.reqs)
	}
}

func TestUploadSizeMismatch(t *testing.T) {
	t.Run("short body deletes object", func(t *testing.T) {
		f, p := newFake(t)
		err := p.Upload(t.Context(), "s.zip", strings.NewReader("12345"), 10)
		if err == nil || !strings.Contains(err.Error(), "size mismatch") {
			t.Fatalf("err = %v", err)
		}
		if f.count("DELETE", "/b/s.zip") != 1 {
			t.Fatalf("object not deleted: %v", f.reqs)
		}
	})
	t.Run("long body fails early", func(t *testing.T) {
		f, p := newFake(t)
		err := p.Upload(t.Context(), "s.zip", strings.NewReader(strings.Repeat("x", 20)), 5)
		if err == nil || !strings.Contains(err.Error(), "size mismatch") {
			t.Fatalf("err = %v", err)
		}
		if f.count("PUT", "") != 0 {
			t.Fatalf("object must not be uploaded: %v", f.reqs)
		}
	})
	t.Run("exact size and unknown size succeed", func(t *testing.T) {
		f, p := newFake(t)
		if err := p.Upload(t.Context(), "s.zip", strings.NewReader("12345"), 5); err != nil {
			t.Fatal(err)
		}
		if err := p.Upload(t.Context(), "u.zip", strings.NewReader("12345"), -1); err != nil {
			t.Fatal(err)
		}
		if f.count("DELETE", "") != 0 {
			t.Fatalf("unexpected delete: %v", f.reqs)
		}
	})
}

func TestMetadataEndpointBlocked(t *testing.T) {
	p, err := NewS3(S3Config{Region: "us-east-1", Bucket: "b", Endpoint: "http://169.254.169.254"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err = p.Stat(ctx, "k")
	if !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("err = %v, want ErrBlockedAddress", err)
	}
}

func TestCustomEndpointUsesPathStyle(t *testing.T) {
	p, err := NewS3(S3Config{Region: "r", Bucket: "b", Endpoint: "http://127.0.0.1:9"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	if !p.client.Options().UsePathStyle {
		t.Error("custom endpoint must force path-style")
	}
	r2, err := NewR2(R2Config{AccountID: "abc", Bucket: "b"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	if !r2.client.Options().UsePathStyle {
		t.Error("r2 must default to path-style")
	}
}
