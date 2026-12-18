// Package gdrive menyimpan artifact di Google Drive (scope drive.file).
//
// Dengan scope drive.file aplikasi hanya melihat file/folder yang ia buat sendiri, sehingga Vaultory
// membuat folder level-atas (default "Vaultory") di My Drive dan menaruh semuanya di bawahnya.
//
// Keamanan:
//   - Semua lalu lintas keluar (Drive API dan endpoint token OAuth, termasuk refresh) memakai
//     http.Client dengan storage.SafeDialer, tanpa proxy, dengan verifikasi TLS utuh.
//   - Key hanya dipetakan ke nama di bawah folder akar; ID file selalu berasal dari respons API
//     (parent chain dimulai dari folder akar), tidak pernah dari key.
//   - Rahasia (client secret, refresh token) tidak pernah masuk pesan error.
package gdrive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"vaultory/internal/storage"
)

const (
	Scope      = drive.DriveFileScope
	folderMime = "application/vnd.google-apps.folder"

	partialSuffix = ".partial"
	oldSuffix     = ".old"
	probeName     = ".vaultory-probe"
	// "." + 16 hex + ".partial" (akhiran sementara terpanjang) harus muat dalam 255 byte nama.
	maxSuffixLen     = 1 + 16 + len(partialSuffix)
	maxSegmentLen    = 255
	defaultChunkSize = 16 << 20
	listFields       = "nextPageToken,files(id,name,size,modifiedTime,mimeType)"
)

type Config struct {
	ClientID   string `json:"client_id"`
	FolderName string `json:"folder_name"`
}

// OAuthConfig membuat konfigurasi OAuth. redirectURL harus nilai tetap dari konfigurasi server
// (bukan dari input request) dan terdaftar di Google Cloud Console.
func OAuthConfig(clientID, clientSecret, redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: clientID, ClientSecret: clientSecret, Endpoint: google.Endpoint,
		RedirectURL: redirectURL, Scopes: []string{Scope},
	}
}

// NewVerifier membuat code verifier PKCE acak (crypto/rand). Simpan bersama state, kirim saat Exchange.
func NewVerifier() string { return oauth2.GenerateVerifier() }

// PKCEOption menambahkan code_challenge (S256) untuk verifier ke URL otorisasi.
func PKCEOption(verifier string) oauth2.AuthCodeOption { return oauth2.S256ChallengeOption(verifier) }

// AuthCodeURL meminta refresh token (offline) dan memaksa layar persetujuan agar refresh token selalu diberikan.
func AuthCodeURL(cfg *oauth2.Config, state string, opts ...oauth2.AuthCodeOption) string {
	return cfg.AuthCodeURL(state, append([]oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.ApprovalForce}, opts...)...)
}

// Exchange menukar authorization code dengan refresh token lewat http.Client yang aman
// (SafeDialer, tanpa proxy). verifier adalah code verifier PKCE (kosong = tanpa PKCE).
// Hanya refresh token yang dikembalikan; error tidak memuat rahasia.
func Exchange(ctx context.Context, cfg *oauth2.Config, code, verifier string) (string, error) {
	hc := newHTTPClient()
	hc.Timeout = 30 * time.Second
	ctx = context.WithValue(ctx, oauth2.HTTPClient, hc)
	var opts []oauth2.AuthCodeOption
	if verifier != "" {
		opts = append(opts, oauth2.VerifierOption(verifier))
	}
	tok, err := cfg.Exchange(ctx, code, opts...)
	if err != nil {
		return "", sanitize(err, cfg.ClientSecret)
	}
	if tok.RefreshToken == "" {
		return "", errors.New("gdrive: google did not return a refresh token; revoke the app's access in your Google account and authorize again")
	}
	return tok.RefreshToken, nil
}

// newHTTPClient: Proxy sengaja nil (SafeDialer hanya efektif pada dial langsung ke tujuan) dan
// verifikasi TLS tidak pernah dimatikan.
func newHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           storage.SafeDialer(15 * time.Second).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
	}}
}

type Provider struct {
	cfg Config
	sec storage.Secrets

	// Hook untuk test (tidak dapat diisi dari konfigurasi akun).
	apiEndpoint string
	tokenURL    string
	chunkSize   int

	mu  sync.Mutex
	svc *drive.Service

	fmu    sync.Mutex // menserialkan pembuatan folder dan melindungi rootID
	rootID string
}

var errNotAuthorized = errors.New("google drive account is not authorized yet: complete the OAuth authorization first")

func New(cfg Config, sec storage.Secrets) (*Provider, error) {
	if cfg.ClientID == "" || sec.ClientSecret == "" {
		return nil, errors.New("gdrive: client_id and client_secret are required")
	}
	if cfg.FolderName == "" {
		cfg.FolderName = "Vaultory"
	}
	if strings.ContainsAny(cfg.FolderName, "/\\") {
		return nil, errors.New("gdrive: folder_name must not contain slashes")
	}
	if cfg.FolderName == "." || cfg.FolderName == ".." || len(cfg.FolderName) > maxSegmentLen ||
		strings.IndexFunc(cfg.FolderName, unicode.IsControl) >= 0 {
		return nil, errors.New("gdrive: invalid folder_name")
	}
	return &Provider{cfg: cfg, sec: sec, chunkSize: defaultChunkSize}, nil
}

func escape(s string) string { return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) }

func reserved(name string) bool {
	return strings.HasSuffix(name, partialSuffix) || strings.HasSuffix(name, oldSuffix) || strings.HasPrefix(name, probeName)
}

func splitKey(key string) (dir, name string, err error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", "", err
	}
	dir, name = path.Split(k)
	if reserved(name) {
		return "", "", fmt.Errorf("%w: reserved name %q", storage.ErrInvalidKey, name)
	}
	if len(name)+maxSuffixLen > maxSegmentLen {
		return "", "", fmt.Errorf("%w: name too long for temporary suffix", storage.ErrInvalidKey)
	}
	return strings.TrimSuffix(dir, "/"), name, nil
}

func randHex() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand tidak pernah gagal pada platform yang didukung
	}
	return hex.EncodeToString(b)
}

// secretError membawa pesan yang sudah disanitasi; rantai error asli sengaja dibuang.
type secretError struct{ msg string }

func (e *secretError) Error() string { return e.msg }

// sanitize membuang isi respons error OAuth (bisa memantulkan kredensial) dan menyensor nilai rahasia.
func sanitize(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		code := re.ErrorCode
		if code == "" {
			code = fmt.Sprintf("http %d", re.Response.StatusCode)
		}
		return &secretError{msg: "gdrive: oauth token request failed: " + redact(code, secrets) + " (re-authorize the account if the refresh token was revoked)"}
	}
	msg := err.Error()
	if red := redact(msg, secrets); red != msg {
		return &secretError{msg: red}
	}
	return err
}

func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return s
}

func (p *Provider) clean(err error) error {
	return sanitize(err, p.sec.ClientSecret, p.sec.RefreshToken)
}

// service membuat klien Drive sekali dan memakainya ulang. Refresh token memakai context.Background
// agar tidak ikut gagal saat context sebuah request dibatalkan; kedua jalur (token dan Drive)
// memakai http.Client yang melewati SafeDialer.
func (p *Provider) service() (*drive.Service, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.svc != nil {
		return p.svc, nil
	}
	if p.sec.RefreshToken == "" {
		return nil, errNotAuthorized
	}
	oc := OAuthConfig(p.cfg.ClientID, p.sec.ClientSecret, "")
	if p.tokenURL != "" {
		oc.Endpoint.TokenURL = p.tokenURL
	}
	tokenClient := newHTTPClient()
	tokenClient.Timeout = 30 * time.Second
	tctx := context.WithValue(context.Background(), oauth2.HTTPClient, tokenClient)
	ts := oc.TokenSource(tctx, &oauth2.Token{RefreshToken: p.sec.RefreshToken})
	hc := &http.Client{Transport: &oauth2.Transport{Source: ts, Base: newHTTPClient().Transport}}
	opts := []option.ClientOption{option.WithHTTPClient(hc)}
	if p.apiEndpoint != "" {
		opts = append(opts, option.WithEndpoint(p.apiEndpoint))
	}
	svc, err := drive.NewService(context.Background(), opts...)
	if err != nil {
		return nil, p.clean(err)
	}
	p.svc = svc
	return svc, nil
}

// children menjalankan query files.list dengan pagination penuh, urut pembuatan (terlama dulu).
func (p *Provider) children(ctx context.Context, svc *drive.Service, q string) ([]*drive.File, error) {
	var out []*drive.File
	token := ""
	for {
		call := svc.Files.List().Q(q).OrderBy("createdTime").Fields(listFields).PageSize(200).Context(ctx)
		if token != "" {
			call = call.PageToken(token)
		}
		res, err := call.Do()
		if err != nil {
			return nil, err
		}
		out = append(out, res.Files...)
		if token = res.NextPageToken; token == "" {
			return out, nil
		}
	}
}

func (p *Provider) findAll(ctx context.Context, svc *drive.Service, parentID, name string, folder bool) ([]*drive.File, error) {
	q := fmt.Sprintf("name = '%s' and '%s' in parents and trashed = false", escape(name), escape(parentID))
	if folder {
		q += " and mimeType = '" + folderMime + "'"
	} else {
		q += " and mimeType != '" + folderMime + "'"
	}
	return p.children(ctx, svc, q)
}

// ensureFolder mencari folder name di parentID; bila create, membuatnya. Pembuatan diserialkan per
// provider (fmu) agar Upload paralel tidak membuat folder ganda.
func (p *Provider) ensureFolder(ctx context.Context, svc *drive.Service, parentID, name string, create bool) (string, error) {
	p.fmu.Lock()
	defer p.fmu.Unlock()
	return p.ensureFolderLocked(ctx, svc, parentID, name, create)
}

// ensureFolderLocked: fmu harus dipegang pemanggil. Setelah membuat folder, hasil di-resolve ulang ke
// folder tertua (proses lain bisa membuat nama yang sama); duplikat kosong yang baru kita buat dihapus.
func (p *Provider) ensureFolderLocked(ctx context.Context, svc *drive.Service, parentID, name string, create bool) (string, error) {
	fs, err := p.findAll(ctx, svc, parentID, name, true)
	if err != nil {
		return "", err
	}
	if len(fs) > 0 {
		return fs[0].Id, nil // bila ada duplikat, selalu pakai yang tertua
	}
	if !create {
		return "", storage.ErrNotFound
	}
	made, err := svc.Files.Create(&drive.File{Name: name, MimeType: folderMime, Parents: []string{parentID}}).Fields("id").Context(ctx).Do()
	if err != nil {
		return "", err
	}
	fs, err = p.findAll(ctx, svc, parentID, name, true)
	if err != nil || len(fs) == 0 || fs[0].Id == made.Id {
		return made.Id, nil
	}
	oldest := fs[0].Id
	cctx, cancel := cleanupCtx(ctx)
	defer cancel()
	if kids, err := p.children(cctx, svc, fmt.Sprintf("'%s' in parents and trashed = false", escape(made.Id))); err == nil && len(kids) == 0 {
		_ = svc.Files.Delete(made.Id).Context(cctx).Do() // best effort
	}
	return oldest, nil
}

// root mengembalikan ID folder akar. ID yang di-cache divalidasi (ada dan tidak di tempat sampah);
// bila hilang atau ter-trash, cache dibuang dan folder di-resolve/dibuat ulang.
func (p *Provider) root(ctx context.Context, svc *drive.Service, create bool) (string, error) {
	p.fmu.Lock()
	defer p.fmu.Unlock()
	if p.rootID != "" {
		f, err := svc.Files.Get(p.rootID).Fields("id,trashed").Context(ctx).Do()
		if err == nil && !f.Trashed {
			return p.rootID, nil
		}
		if err != nil && !isNotFound(err) {
			return "", err
		}
		p.rootID = ""
	}
	id, err := p.ensureFolderLocked(ctx, svc, "root", p.cfg.FolderName, create)
	if err != nil {
		return "", err
	}
	p.rootID = id
	return id, nil
}

func (p *Provider) folderFor(ctx context.Context, svc *drive.Service, dir string, create bool) (string, error) {
	id, err := p.root(ctx, svc, create)
	if err != nil {
		return "", err
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" {
			continue
		}
		if id, err = p.ensureFolder(ctx, svc, id, seg, create); err != nil {
			return "", err
		}
	}
	return id, nil
}

func (p *Provider) Test(ctx context.Context) error {
	svc, err := p.service()
	if err != nil {
		return err
	}
	if _, err := p.root(ctx, svc, true); err != nil {
		return fmt.Errorf("cannot access Google Drive: %w", p.clean(err))
	}
	return nil
}

func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

func rename(ctx context.Context, svc *drive.Service, id, name string) error {
	_, err := svc.Files.Update(id, &drive.File{Name: name}).Fields("id").Context(ctx).Do()
	return err
}

func isNotFound(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusNotFound
}

// Upload mengunggah ke nama sementara <name>.<hex>.partial (resumable per chunk), memverifikasi ukuran,
// lalu menggantikan objek lama: yang lama diganti nama ke .old, partial di-rename ke nama final,
// kemudian .old dihapus (dikembalikan bila rename final gagal). Drive mengizinkan nama ganda, jadi
// semua duplikat lama ikut digantikan sehingga hasil akhir selalu satu file per key.
func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	dir, name, err := splitKey(key)
	if err != nil {
		return err
	}
	svc, err := p.service()
	if err != nil {
		return err
	}
	parent, err := p.folderFor(ctx, svc, dir, true)
	if err != nil {
		return p.clean(err)
	}
	tmpName := name + "." + randHex() + partialSuffix
	body := storage.CtxReader(ctx, r)
	out, err := svc.Files.Create(&drive.File{Name: tmpName, Parents: []string{parent}}).
		Media(body, googleapi.ChunkSize(p.chunkSize)).Fields("id,size").Context(ctx).Do()
	if err != nil {
		return p.clean(err)
	}
	cctx, cancel := cleanupCtx(ctx)
	defer cancel()
	discard := func() { _ = svc.Files.Delete(out.Id).Context(cctx).Do() }
	if err := ctx.Err(); err != nil {
		discard()
		return err
	}
	if size >= 0 && out.Size != size {
		discard()
		return fmt.Errorf("gdrive: remote size %d, expected %d", out.Size, size)
	}

	olds, err := p.findAll(ctx, svc, parent, name, false)
	if err != nil {
		discard()
		return p.clean(err)
	}
	type moved struct{ id, tmp string }
	var done []moved
	restore := func() {
		for _, m := range done {
			_ = rename(cctx, svc, m.id, name)
		}
		discard()
	}
	for _, o := range olds {
		tmp := name + "." + randHex() + oldSuffix
		if err := rename(ctx, svc, o.Id, tmp); err != nil {
			restore()
			return p.clean(err)
		}
		done = append(done, moved{o.Id, tmp})
	}
	if err := rename(ctx, svc, out.Id, name); err != nil {
		restore()
		return p.clean(err)
	}
	for _, m := range done {
		_ = svc.Files.Delete(m.id).Context(cctx).Do() // best effort; .old tersembunyi dari List
	}
	return nil
}

func (p *Provider) lookup(ctx context.Context, key string) ([]*drive.File, *drive.Service, error) {
	dir, name, err := splitKey(key)
	if err != nil {
		return nil, nil, err
	}
	svc, err := p.service()
	if err != nil {
		return nil, nil, err
	}
	parent, err := p.folderFor(ctx, svc, dir, false)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, svc, storage.ErrNotFound
	}
	if err != nil {
		return nil, nil, p.clean(err)
	}
	fs, err := p.findAll(ctx, svc, parent, name, false)
	if err != nil {
		return nil, nil, p.clean(err)
	}
	if len(fs) == 0 {
		return nil, svc, storage.ErrNotFound
	}
	return fs, svc, nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	fs, _, err := p.lookup(ctx, key)
	if err != nil {
		return storage.Object{}, err
	}
	f := fs[0]
	mod, _ := time.Parse(time.RFC3339, f.ModifiedTime)
	return storage.Object{Key: key, Size: f.Size, ModTime: mod}, nil
}

// Delete idempoten dan menghapus semua duplikat bernama sama di folder tujuan.
func (p *Provider) Delete(ctx context.Context, key string) error {
	fs, svc, err := p.lookup(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range fs {
		if err := svc.Files.Delete(f.Id).Context(ctx).Do(); err != nil && !isNotFound(err) {
			return p.clean(err)
		}
	}
	return nil
}

// List mengembalikan objek di bawah prefix. Prefix bersifat berbasis direktori (bukan string prefix
// per karakter): "a/b" berarti folder a/b, sehingga "a/b" tidak cocok dengan "a/bc/x".
func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	svc, err := p.service()
	if err != nil {
		return nil, err
	}
	start, err := p.folderFor(ctx, svc, pre, false)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, p.clean(err)
	}
	type node struct{ id, key string }
	queue := []node{{start, pre}}
	seen := map[string]bool{}
	var out []storage.Object
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		fs, err := p.children(ctx, svc, fmt.Sprintf("'%s' in parents and trashed = false", escape(n.id)))
		if err != nil {
			return nil, p.clean(err)
		}
		for _, f := range fs {
			if f.Name == "" || strings.Contains(f.Name, "/") {
				continue // tidak dapat dipetakan ke key
			}
			k := storage.JoinKey(n.key, f.Name)
			if f.MimeType == folderMime {
				queue = append(queue, node{f.Id, k})
				continue
			}
			if reserved(f.Name) || seen[k] {
				continue
			}
			if _, err := storage.CleanKey(k); err != nil {
				continue
			}
			seen[k] = true
			mod, _ := time.Parse(time.RFC3339, f.ModifiedTime)
			out = append(out, storage.Object{Key: k, Size: f.Size, ModTime: mod})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
