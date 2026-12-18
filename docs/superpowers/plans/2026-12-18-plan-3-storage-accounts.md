# Vaultory Plan 3 — Storage Providers & Multi-Account Management Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Interface `storage.Provider` dengan enam provider (local, SFTP, FTP/FTPS, S3, R2, Google Drive), penyimpanan **banyak akun per provider** dengan rahasia terenkripsi, dan API CRUD/test akun (termasuk pemindaian host key SFTP dan OAuth Google Drive).

**Architecture:** Tiap provider adalah paket mandiri dengan `Config` (non-rahasia), `New(cfg, storage.Secrets)` yang **tidak** melakukan I/O jaringan, dan implementasi `storage.Provider`. `accounts` memetakan baris `storage_accounts` → provider lewat `Factory` (satu instance per akun, tanpa singleton per provider), sehingga dua akun Google Drive punya token terpisah. Worker (Plan 4b) hanya bergantung pada `accounts.ProviderFactory`.

**Tech Stack:** `github.com/pkg/sftp`, `golang.org/x/crypto/ssh`, `github.com/secsy/goftp`, AWS SDK for Go v2 (`s3`, `feature/s3/manager`), `google.golang.org/api/drive/v3`, `golang.org/x/oauth2`.

**Prasyarat:** Plan 1 dan 2 selesai.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §8.

**Perubahan terhadap spec (diputuskan di plan ini):**
1. `storage.Provider` mendapat method `Stat` (verifikasi ukuran setelah upload).
2. Google Drive memakai `folder_name` (folder level-atas yang **dibuat oleh Vaultory**), bukan `folder_id`: scope `drive.file` hanya mengizinkan akses ke file/folder yang dibuat aplikasi, sehingga ID folder buatan user akan 404.
3. S3/R2 berada di paket `internal/storage/objstore`.
4. Callback OAuth tidak memakai cookie sesi (SameSite=Strict tidak dikirim pada redirect lintas-situs); keamanannya memakai `state` acak sekali-pakai yang terikat ke akun dan kedaluwarsa 10 menit.
5. SSRF dicegah di level dial (`storage.SafeDialer`): alamat link-local (`169.254.0.0/16`, `fe80::/10`), unspecified, dan multicast ditolak setelah DNS resolve; jaringan privat tetap diizinkan.

**Konvensi:** perintah dari `D:\Development\vaultory`, Git Bash. Test provider jaringan yang butuh server nyata (FTP, S3, Google Drive) ditandai `//go:build integration` dan dijalankan dengan `go test -tags integration ./...` + variabel lingkungan yang disebut di task masing-masing.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `internal/storage/storage.go` | `Provider`, `Object`, `Secrets`, `HostKeyError`, `CleanKey`, `CtxReader`, `JoinKey` |
| `internal/storage/netguard.go` | `SafeDialer`, `blockedIP` |
| `internal/storage/local/local.go` | provider filesystem lokal |
| `internal/storage/sftp/sftp.go` | provider SFTP + `ScanHostKey` |
| `internal/storage/ftp/ftp.go` | provider FTP/FTPS |
| `internal/storage/objstore/objstore.go` | provider S3 dan R2 |
| `internal/storage/gdrive/gdrive.go` | provider Google Drive + helper OAuth |
| `internal/accounts/model.go` | `Provider` enum, `Account`, `Input`, `PublicAccount` |
| `internal/accounts/factory.go` | `ProviderFactory`, `Factory` |
| `internal/accounts/store.go` | CRUD `storage_accounts` + enkripsi rahasia |
| `internal/accounts/oauth.go` | state OAuth sekali-pakai |
| `internal/accounts/service.go` | validasi, test koneksi, OAuth Google Drive |
| `internal/api/handlers_accounts.go` | endpoint `/storage-accounts`, `/oauth/gdrive/callback` |

---

### Task 0: Kontrak storage, utilitas kunci, dan penjaga jaringan

**Files:**
- Create: `internal/storage/storage.go`, `internal/storage/netguard.go`
- Test: `internal/storage/storage_test.go`, `internal/storage/netguard_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/storage/storage_test.go`:
```go
package storage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCleanKey(t *testing.T) {
	good := []string{"a.zip", "dir/a.zip", "db-a/job/20260101-a.zip", "dir/file:1.zip"}
	for _, k := range good {
		if got, err := CleanKey(k); err != nil || got != k {
			t.Errorf("CleanKey(%q) = %q, %v", k, got, err)
		}
	}
	bad := []string{"", ".", "..", "../x", "a/../b", "/abs", "a//b", `a\b`, "a/\x00b", "a/"}
	for _, k := range bad {
		if _, err := CleanKey(k); err == nil {
			t.Errorf("CleanKey(%q) must fail", k)
		}
	}
}

func TestCleanPrefix(t *testing.T) {
	if p, err := CleanPrefix(""); err != nil || p != "" {
		t.Errorf("empty prefix: %q %v", p, err)
	}
	if p, err := CleanPrefix("dir/sub/"); err != nil || p != "dir/sub" {
		t.Errorf("trailing slash: %q %v", p, err)
	}
	if _, err := CleanPrefix("../x"); err == nil {
		t.Error("traversal prefix must fail")
	}
}

func TestJoinKey(t *testing.T) {
	cases := []struct{ in []string; want string }{
		{[]string{"a", "b.zip"}, "a/b.zip"},
		{[]string{"", "b.zip"}, "b.zip"},
		{[]string{"/a/", "/b/", "c.zip"}, "a/b/c.zip"},
	}
	for _, c := range cases {
		if got := JoinKey(c.in...); got != c.want {
			t.Errorf("JoinKey(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCtxReaderStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := CtxReader(ctx, strings.NewReader("hello world"))
	buf := make([]byte, 5)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := r.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if _, err := io.ReadAll(CtxReader(context.Background(), strings.NewReader("x"))); err != nil {
		t.Fatal(err)
	}
}

func TestSecretsMergeAndSet(t *testing.T) {
	old := Secrets{Password: "p", RefreshToken: "r"}
	merged := old.Merge(Secrets{Password: "new", AccessKey: "ak"})
	if merged.Password != "new" || merged.RefreshToken != "r" || merged.AccessKey != "ak" {
		t.Fatalf("merge wrong: %+v", merged)
	}
	set := merged.Set()
	if !set["password"] || !set["refresh_token"] || !set["access_key"] || set["secret_key"] {
		t.Fatalf("set flags wrong: %v", set)
	}
	if (Secrets{}).IsEmpty() != true || merged.IsEmpty() {
		t.Fatal("IsEmpty wrong")
	}
}

func TestHostKeyErrorMessage(t *testing.T) {
	e := &HostKeyError{Fingerprint: "SHA256:abc"}
	if !strings.Contains(e.Error(), "SHA256:abc") {
		t.Fatal(e.Error())
	}
	var target *HostKeyError
	if !errors.As(error(e), &target) {
		t.Fatal("errors.As must work")
	}
}
```

`internal/storage/netguard_test.go`:
```go
package storage

import (
	"net"
	"testing"
)

func TestBlockedIP(t *testing.T) {
	cases := map[string]bool{
		"169.254.169.254": true,  // metadata cloud
		"fe80::1":         true,
		"0.0.0.0":         true,
		"::":              true,
		"224.0.0.1":       true,
		"127.0.0.1":       false, // loopback boleh (self-hosted)
		"10.0.0.5":        false,
		"192.168.1.10":    false,
		"8.8.8.8":         false,
	}
	for s, want := range cases {
		if got := blockedIP(net.ParseIP(s)); got != want {
			t.Errorf("blockedIP(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestSafeDialerRejectsLinkLocal(t *testing.T) {
	d := SafeDialer(0)
	if _, err := d.Dial("tcp", "169.254.169.254:80"); err == nil {
		t.Fatal("link-local dial must be rejected")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/ -v`
Expected: FAIL (`undefined: CleanKey`)

- [ ] **Step 3: Implementasi `storage.go`**

`internal/storage/storage.go`:
```go
// Package storage mendefinisikan kontrak provider penyimpanan tujuan backup.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

var ErrNotFound = errors.New("storage: object not found")

type Object struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// Provider adalah satu akun tujuan. Semua key memakai "/" dan relatif terhadap akar akun.
type Provider interface {
	Test(ctx context.Context) error
	Upload(ctx context.Context, key string, r io.Reader, size int64) error
	Stat(ctx context.Context, key string) (Object, error) // ErrNotFound bila tidak ada
	Delete(ctx context.Context, key string) error          // idempoten
	List(ctx context.Context, prefix string) ([]Object, error)
}

// Secrets menampung semua kemungkinan rahasia akun; tiap provider hanya memakai sebagian.
type Secrets struct {
	Password     string `json:"password,omitempty"`
	PrivateKey   string `json:"private_key,omitempty"`
	Passphrase   string `json:"passphrase,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	SecretKey    string `json:"secret_key,omitempty"`
}

func (s Secrets) IsEmpty() bool { return s == Secrets{} }

// Merge: field tak-kosong pada in menimpa; field kosong dipertahankan (dipakai saat update akun).
func (s Secrets) Merge(in Secrets) Secrets {
	pick := func(old, new string) string {
		if new != "" {
			return new
		}
		return old
	}
	return Secrets{
		Password:     pick(s.Password, in.Password),
		PrivateKey:   pick(s.PrivateKey, in.PrivateKey),
		Passphrase:   pick(s.Passphrase, in.Passphrase),
		ClientSecret: pick(s.ClientSecret, in.ClientSecret),
		RefreshToken: pick(s.RefreshToken, in.RefreshToken),
		AccessKey:    pick(s.AccessKey, in.AccessKey),
		SecretKey:    pick(s.SecretKey, in.SecretKey),
	}
}

// Set mengembalikan nama field rahasia yang terisi (untuk UI; nilainya tidak pernah dikirim).
func (s Secrets) Set() map[string]bool {
	m := map[string]bool{}
	for k, v := range map[string]string{
		"password": s.Password, "private_key": s.PrivateKey, "passphrase": s.Passphrase,
		"client_secret": s.ClientSecret, "refresh_token": s.RefreshToken,
		"access_key": s.AccessKey, "secret_key": s.SecretKey,
	} {
		if v != "" {
			m[k] = true
		}
	}
	return m
}

// HostKeyError dikembalikan SFTP saat host key belum dikonfirmasi atau berubah.
type HostKeyError struct {
	Fingerprint string
	Mismatch    bool
}

func (e *HostKeyError) Error() string {
	if e.Mismatch {
		return fmt.Sprintf("host key changed: server presented %s", e.Fingerprint)
	}
	return fmt.Sprintf("host key not trusted yet: server presented %s", e.Fingerprint)
}

// CleanKey menolak key kosong, absolut, bertraversal, ber-backslash, atau tidak ter-normalisasi.
func CleanKey(key string) (string, error) {
	if key == "" || strings.ContainsAny(key, "\\\x00") {
		return "", fmt.Errorf("invalid storage key %q", key)
	}
	clean := path.Clean(key)
	if clean != key || clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid storage key %q", key)
	}
	return clean, nil
}

// CleanPrefix seperti CleanKey tetapi boleh kosong dan membuang "/" di ujung.
func CleanPrefix(prefix string) (string, error) {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		return "", nil
	}
	return CleanKey(prefix)
}

// JoinKey menggabungkan bagian key, mengabaikan bagian kosong dan "/" di tepi.
func JoinKey(parts ...string) string {
	var segs []string
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			segs = append(segs, p)
		}
	}
	return path.Join(segs...)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// CtxReader membuat io.Copy/upload berhenti segera setelah ctx dibatalkan.
func CtxReader(ctx context.Context, r io.Reader) io.Reader { return ctxReader{ctx: ctx, r: r} }
```

- [ ] **Step 4: Implementasi `netguard.go`**

`internal/storage/netguard.go`:
```go
package storage

import (
	"fmt"
	"net"
	"syscall"
	"time"
)

// blockedIP true untuk alamat yang tidak pernah sah sebagai tujuan backup (metadata cloud, unspecified, multicast).
// Loopback dan jaringan privat sengaja diizinkan karena Vaultory self-hosted.
func blockedIP(ip net.IP) bool {
	return ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast()
}

// SafeDialer memeriksa alamat yang sudah di-resolve tepat sebelum koneksi dibuat (tahan DNS rebinding).
func SafeDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: timeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if blockedIP(net.ParseIP(host)) {
				return fmt.Errorf("connection to %s is not allowed", host)
			}
			return nil
		},
	}
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/storage && go test ./internal/storage/ -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/storage
git commit -m "feat(storage): provider contract, key helpers, secrets, ssrf-safe dialer"
```

---

### Task 1: Provider lokal

**Files:**
- Create: `internal/storage/local/local.go`
- Test: `internal/storage/local/local_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/storage/local/local_test.go`:
```go
package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func newProv(t *testing.T) (*Provider, string) {
	t.Helper()
	base := t.TempDir()
	p, err := New(Config{BasePath: base}, storage.Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	return p, base
}

func TestNewRequiresAbsolutePath(t *testing.T) {
	if _, err := New(Config{BasePath: "relative/dir"}, storage.Secrets{}); err == nil {
		t.Fatal("relative base_path must be rejected")
	}
	if _, err := New(Config{}, storage.Secrets{}); err == nil {
		t.Fatal("empty base_path must be rejected")
	}
}

func TestUploadStatListDelete(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/y.zip", strings.NewReader("hello!"), -1); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(base, "db-a", "job", "x.zip"))
	if string(data) != "hello" {
		t.Fatalf("content = %q", data)
	}
	obj, err := p.Stat(ctx, "db-a/job/x.zip")
	if err != nil || obj.Size != 5 || obj.Key != "db-a/job/x.zip" {
		t.Fatalf("stat = %+v %v", obj, err)
	}
	list, err := p.List(ctx, "db-a/job")
	if err != nil || len(list) != 2 || list[0].Key != "db-a/job/x.zip" || list[1].Key != "db-a/job/y.zip" {
		t.Fatalf("list = %+v %v", list, err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "db-a/job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("stat after delete: %v", err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if list, err := p.List(ctx, "nope"); err != nil || len(list) != 0 {
		t.Fatalf("list of missing prefix: %v %v", list, err)
	}
}

func TestTraversalRejected(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	for _, key := range []string{"../evil.zip", "/etc/passwd", "a/../../evil"} {
		if err := p.Upload(ctx, key, strings.NewReader("x"), 1); err == nil {
			t.Errorf("upload %q must fail", key)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(base), "evil.zip")); err == nil {
		t.Fatal("file escaped base path")
	}
}

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n > 0 {
		f.n--
		p[0] = 'x'
		return 1, nil
	}
	return 0, errors.New("network lost")
}

func TestFailedUploadLeavesNoFiles(t *testing.T) {
	p, base := newProv(t)
	if err := p.Upload(context.Background(), "a/x.zip", &failingReader{n: 3}, -1); err == nil {
		t.Fatal("expected error")
	}
	var found []string
	filepath.WalkDir(base, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("leftover files: %v", found)
	}
}

func TestSizeMismatchFails(t *testing.T) {
	p, base := newProv(t)
	err := p.Upload(context.Background(), "x.zip", strings.NewReader("abc"), 10)
	if err == nil {
		t.Fatal("size mismatch must fail")
	}
	if _, statErr := os.Stat(filepath.Join(base, "x.zip")); statErr == nil {
		t.Fatal("final file must not exist after size mismatch")
	}
}

func TestListIgnoresPartialFiles(t *testing.T) {
	p, base := newProv(t)
	os.WriteFile(filepath.Join(base, "a.zip.partial"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(base, "b.zip"), []byte("x"), 0o644)
	list, _ := p.List(context.Background(), "")
	if len(list) != 1 || list[0].Key != "b.zip" {
		t.Fatalf("list = %+v", list)
	}
}

var _ io.Reader = (*failingReader)(nil)
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/local/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 3: Implementasi**

`internal/storage/local/local.go`:
```go
// Package local menyimpan artifact di filesystem lokal.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"vaultory/internal/storage"
)

type Config struct {
	BasePath string `json:"base_path"`
}

type Provider struct{ base string }

func New(cfg Config, _ storage.Secrets) (*Provider, error) {
	if cfg.BasePath == "" || !filepath.IsAbs(cfg.BasePath) {
		return nil, errors.New("local: base_path must be an absolute path")
	}
	return &Provider{base: filepath.Clean(cfg.BasePath)}, nil
}

// resolve mengubah key menjadi path absolut yang dijamin berada di bawah base.
func (p *Provider) resolve(key string) (string, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", err
	}
	full := filepath.Join(p.base, filepath.FromSlash(k))
	rel, err := filepath.Rel(p.base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("local: key %q escapes base path", key)
	}
	return full, nil
}

func (p *Provider) Test(ctx context.Context) error {
	if err := os.MkdirAll(p.base, 0o755); err != nil {
		return fmt.Errorf("create base path: %w", err)
	}
	f, err := os.CreateTemp(p.base, ".vaultory-probe-*")
	if err != nil {
		return fmt.Errorf("base path is not writable: %w", err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	full, err := p.resolve(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	n, err := io.Copy(f, storage.CtxReader(ctx, r))
	if err != nil {
		return fail(err)
	}
	if size >= 0 && n != size {
		return fail(fmt.Errorf("local: wrote %d bytes, expected %d", n, size))
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, full); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	full, err := p.resolve(key)
	if err != nil {
		return storage.Object{}, err
	}
	st, err := os.Stat(full)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && st.IsDir()) {
		return storage.Object{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.Object{}, err
	}
	return storage.Object{Key: key, Size: st.Size(), ModTime: st.ModTime()}, nil
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	full, err := p.resolve(key)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	root := p.base
	if pre != "" {
		root = filepath.Join(p.base, filepath.FromSlash(pre))
	}
	var out []storage.Object
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if errors.Is(werr, fs.ErrNotExist) {
				return nil
			}
			return werr
		}
		if d.IsDir() || strings.HasSuffix(d.Name(), ".partial") || strings.HasPrefix(d.Name(), ".vaultory-probe-") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(p.base, path)
		out = append(out, storage.Object{Key: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/storage && go test ./internal/storage/local/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/storage/local
git commit -m "feat(storage/local): atomic local filesystem provider"
```

---

### Task 2: Model akun, validasi, dan factory

**Files:**
- Create: `internal/accounts/model.go`, `internal/accounts/factory.go`
- Test: `internal/accounts/factory_test.go`

Task ini mendaftarkan hanya provider `local`; provider lain ditambahkan ke `buildProvider` pada Task 4–7.

- [ ] **Step 1: Test (gagal dulu)**

`internal/accounts/factory_test.go`:
```go
package accounts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestFactoryBuildsLocal(t *testing.T) {
	f := NewFactory()
	base := strings.ReplaceAll(t.TempDir(), `\`, `/`)
	p, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"` + base + `"}`)})
	if err != nil || p == nil {
		t.Fatalf("build: %v", err)
	}
}

func TestFactoryRejectsUnknownFieldsAndProviders(t *testing.T) {
	f := NewFactory()
	if _, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`{"base_path":"/x","bogus":1}`)}); err == nil {
		t.Error("unknown config field must be rejected")
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderLocal, Config: raw(`not json`)}); err == nil {
		t.Error("invalid json must be rejected")
	}
	if _, err := f.Build(context.Background(), Account{Provider: "dropbox", Config: raw(`{}`)}); err == nil {
		t.Error("unknown provider must be rejected")
	}
}

func TestProviderValid(t *testing.T) {
	for _, p := range []Provider{ProviderLocal, ProviderFTP, ProviderSFTP, ProviderGDrive, ProviderS3, ProviderR2} {
		if !p.Valid() {
			t.Errorf("%s must be valid", p)
		}
	}
	if Provider("x").Valid() {
		t.Error("x must be invalid")
	}
}

func TestPublicHidesSecrets(t *testing.T) {
	a := Account{ID: "1", Name: "n", Provider: ProviderS3, Config: raw(`{}`), Secrets: storage.Secrets{AccessKey: "AK", SecretKey: "SK"}}
	b, _ := json.Marshal(a.Public())
	if strings.Contains(string(b), `"AK"`) || strings.Contains(string(b), `"SK"`) {
		t.Fatalf("secret leaked: %s", b)
	}
	if !strings.Contains(string(b), `"access_key":true`) {
		t.Fatalf("secrets_set flags missing: %s", b)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/accounts/ -v`
Expected: FAIL (`undefined: NewFactory`)

- [ ] **Step 3: Implementasi model**

`internal/accounts/model.go`:
```go
// Package accounts mengelola banyak akun storage (beberapa per provider) dan membangun provider darinya.
package accounts

import (
	"encoding/json"
	"time"

	"vaultory/internal/storage"
)

type Provider string

const (
	ProviderLocal  Provider = "local"
	ProviderFTP    Provider = "ftp"
	ProviderSFTP   Provider = "sftp"
	ProviderGDrive Provider = "gdrive"
	ProviderS3     Provider = "s3"
	ProviderR2     Provider = "r2"
)

func (p Provider) Valid() bool {
	switch p {
	case ProviderLocal, ProviderFTP, ProviderSFTP, ProviderGDrive, ProviderS3, ProviderR2:
		return true
	}
	return false
}

// Account memuat rahasia yang sudah didekripsi; jangan pernah men-serialize langsung ke klien (gunakan Public).
type Account struct {
	ID              string
	Name            string
	Provider        Provider
	Config          json.RawMessage
	Secrets         storage.Secrets
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastTestAt      *time.Time
	LastTestOK      *bool
	LastTestMessage string
}

// Input adalah payload create/update. Pada update, field rahasia kosong = tidak diubah.
type Input struct {
	Name     string          `json:"name"`
	Provider Provider        `json:"provider"`
	Config   json.RawMessage `json:"config"`
	Secrets  storage.Secrets `json:"secrets"`
}

type PublicAccount struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Provider        Provider        `json:"provider"`
	Config          json.RawMessage `json:"config"`
	SecretsSet      map[string]bool `json:"secrets_set"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	LastTestAt      *time.Time      `json:"last_test_at"`
	LastTestOK      *bool           `json:"last_test_ok"`
	LastTestMessage string          `json:"last_test_message"`
}

func (a Account) Public() PublicAccount {
	return PublicAccount{
		ID: a.ID, Name: a.Name, Provider: a.Provider, Config: a.Config, SecretsSet: a.Secrets.Set(),
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		LastTestAt: a.LastTestAt, LastTestOK: a.LastTestOK, LastTestMessage: a.LastTestMessage,
	}
}
```

- [ ] **Step 4: Implementasi factory**

`internal/accounts/factory.go`:
```go
package accounts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"vaultory/internal/storage"
	"vaultory/internal/storage/local"
)

// ProviderFactory dipakai worker/retention untuk mendapatkan provider dari sebuah akun.
type ProviderFactory interface {
	Build(ctx context.Context, a Account) (storage.Provider, error)
}

type Factory struct{}

func NewFactory() *Factory { return &Factory{} }

func strictDecode(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	return nil
}

// Build membuat provider baru dari akun. Tidak melakukan I/O jaringan; konfigurasi tidak valid → error.
func (Factory) Build(ctx context.Context, a Account) (storage.Provider, error) {
	switch a.Provider {
	case ProviderLocal:
		var c local.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return local.New(c, a.Secrets)
	}
	return nil, fmt.Errorf("unsupported storage provider %q", a.Provider)
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/accounts && go test ./internal/accounts/ -v`
Expected: PASS. Catatan: pada Windows path JSON memakai `/` (test mengganti `\`); `filepath.IsAbs("C:/x")` bernilai true.

- [ ] **Step 6: Commit**

```bash
git add internal/accounts
git commit -m "feat(accounts): account model and provider factory (local)"
```

---

### Task 3: Store akun (multi-akun, rahasia terenkripsi)

**Files:**
- Create: `internal/accounts/store.go`
- Test: `internal/accounts/store_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/accounts/store_test.go`:
```go
package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, err := secret.NewBox(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db, box), db
}

func gdrive(name, token string) Input {
	return Input{Name: name, Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`),
		Secrets: storage.Secrets{ClientSecret: "cs-" + name, RefreshToken: token}}
}

func TestMultipleAccountsSameProvider(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a1, err := s.Create(ctx, gdrive("gdrive-1", "tok1"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.Create(ctx, gdrive("gdrive-2", "tok2"))
	if err != nil {
		t.Fatal(err)
	}
	if a1.ID == a2.ID {
		t.Fatal("ids must differ")
	}
	got1, _ := s.Get(ctx, a1.ID)
	got2, _ := s.Get(ctx, a2.ID)
	if got1.Secrets.RefreshToken != "tok1" || got2.Secrets.RefreshToken != "tok2" {
		t.Fatalf("tokens crossed: %q %q", got1.Secrets.RefreshToken, got2.Secrets.RefreshToken)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d err=%v", len(list), err)
	}
}

func TestSecretsAreEncryptedAtRest(t *testing.T) {
	s, db := newStore(t)
	if _, err := s.Create(context.Background(), gdrive("g", "super-refresh-token")); err != nil {
		t.Fatal(err)
	}
	var enc, cfg string
	db.QueryRow(`SELECT secrets_enc, config_json FROM storage_accounts`).Scan(&enc, &cfg)
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "super-refresh-token") || strings.Contains(cfg, "super-refresh-token") {
		t.Fatalf("secrets not encrypted: %q / %q", enc, cfg)
	}
}

func TestEmptySecretsStoredEmpty(t *testing.T) {
	s, db := newStore(t)
	s.Create(context.Background(), Input{Name: "loc", Provider: ProviderLocal, Config: raw(`{"base_path":"/x"}`)})
	var enc string
	db.QueryRow(`SELECT secrets_enc FROM storage_accounts`).Scan(&enc)
	if enc != "" {
		t.Fatalf("expected empty secrets_enc, got %q", enc)
	}
}

func TestDuplicateNameRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Create(ctx, gdrive("same", "a"))
	if _, err := s.Create(ctx, gdrive("same", "b")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestUpdateKeepsBlankSecretsAndRenames(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "keep-me"))

	in := Input{Name: "g-renamed", Provider: ProviderGDrive, Config: raw(`{"client_id":"new-cid"}`),
		Secrets: storage.Secrets{ClientSecret: "new-cs"}}
	upd, err := s.Update(ctx, a.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != "g-renamed" || string(upd.Config) != `{"client_id":"new-cid"}` {
		t.Fatalf("update not applied: %+v", upd)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.Secrets.RefreshToken != "keep-me" || got.Secrets.ClientSecret != "new-cs" {
		t.Fatalf("secret merge wrong: %+v", got.Secrets)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestUpdateCannotChangeProvider(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "t"))
	_, err := s.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderS3, Config: raw(`{}`)})
	if err == nil {
		t.Fatal("changing provider must fail")
	}
}

func TestDeleteBlockedWhenUsedByJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "t"))
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at) VALUES('j1','Nightly','files','{"paths":["/x"]}','x','x')`)
	db.Exec(`INSERT INTO backup_job_destinations(job_id,account_id) VALUES('j1',?)`, a.ID)

	err := s.Delete(ctx, a.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) || len(inUse.Jobs) != 1 || inUse.Jobs[0] != "Nightly" {
		t.Fatalf("want InUseError listing Nightly, got %v", err)
	}
	db.Exec(`DELETE FROM backup_job_destinations`)
	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound after delete, got %v", err)
	}
}

func TestRecordTest(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "t"))
	if err := s.RecordTest(ctx, a.ID, false, "auth failed"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestMessage != "auth failed" || got.LastTestAt == nil {
		t.Fatalf("test result not recorded: %+v", got)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/accounts/ -run 'Multiple|Encrypted|Empty|Duplicate|Update|Delete|Record' -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 3: Implementasi**

`internal/accounts/store.go`:
```go
package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

var (
	ErrNotFound  = errors.New("accounts: not found")
	ErrNameTaken = errors.New("accounts: name already in use")
)

// InUseError dikembalikan saat akun masih dipakai job.
type InUseError struct{ Jobs []string }

func (e *InUseError) Error() string {
	return "storage account is used by: " + strings.Join(e.Jobs, ", ")
}

type Store struct {
	db  *sql.DB
	box *secret.Box
	now func() time.Time
}

func NewStore(db *sql.DB, box *secret.Box) *Store { return &Store{db: db, box: box, now: time.Now} }

const cols = `id, name, provider, config_json, secrets_enc, created_at, updated_at, last_test_at, last_test_ok, last_test_message`

func (s *Store) encrypt(sec storage.Secrets) (string, error) {
	if sec.IsEmpty() {
		return "", nil
	}
	b, err := json.Marshal(sec)
	if err != nil {
		return "", err
	}
	return s.box.Encrypt(b)
}

func (s *Store) decrypt(enc string) (storage.Secrets, error) {
	var sec storage.Secrets
	if enc == "" {
		return sec, nil
	}
	b, err := s.box.Decrypt(enc)
	if err != nil {
		return sec, err
	}
	return sec, json.Unmarshal(b, &sec)
}

func (s *Store) scan(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var prov, cfg, enc, created, updated string
	var testAt sql.NullString
	var testOK sql.NullInt64
	if err := row.Scan(&a.ID, &a.Name, &prov, &cfg, &enc, &created, &updated, &testAt, &testOK, &a.LastTestMessage); err != nil {
		return Account{}, err
	}
	a.Provider = Provider(prov)
	a.Config = json.RawMessage(cfg)
	var err error
	if a.Secrets, err = s.decrypt(enc); err != nil {
		return Account{}, fmt.Errorf("account %s: %w", a.Name, err)
	}
	a.CreatedAt, _ = domain.ParseTime(created)
	a.UpdatedAt, _ = domain.ParseTime(updated)
	if testAt.Valid {
		t, _ := domain.ParseTime(testAt.String)
		a.LastTestAt = &t
	}
	if testOK.Valid {
		ok := testOK.Int64 == 1
		a.LastTestOK = &ok
	}
	return a, nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Store) Create(ctx context.Context, in Input) (Account, error) {
	enc, err := s.encrypt(in.Secrets)
	if err != nil {
		return Account{}, err
	}
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	cfg := string(in.Config)
	if cfg == "" {
		cfg = "{}"
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO storage_accounts(id,name,provider,config_json,secrets_enc,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, in.Name, string(in.Provider), cfg, enc, now, now)
	if isUnique(err) {
		return Account{}, ErrNameTaken
	}
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Account, error) {
	a, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM storage_accounts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func (s *Store) List(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM storage_accounts ORDER BY provider, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Update mengganti nama dan config; rahasia di-merge (field kosong dipertahankan). Provider tidak boleh berubah.
func (s *Store) Update(ctx context.Context, id string, in Input) (Account, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	if in.Provider != cur.Provider {
		return Account{}, errors.New("accounts: provider cannot be changed")
	}
	enc, err := s.encrypt(cur.Secrets.Merge(in.Secrets))
	if err != nil {
		return Account{}, err
	}
	cfg := string(in.Config)
	if cfg == "" {
		cfg = "{}"
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE storage_accounts SET name=?, config_json=?, secrets_enc=?, updated_at=? WHERE id=?`,
		in.Name, cfg, enc, domain.FormatTime(s.now()), id)
	if isUnique(err) {
		return Account{}, ErrNameTaken
	}
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Delete(ctx context.Context, id string) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT j.name FROM backup_job_destinations d JOIN backup_jobs j ON j.id = d.job_id
		 WHERE d.account_id = ? ORDER BY j.name`, id)
	if err != nil {
		return err
	}
	var jobs []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, n)
	}
	rows.Close()
	if len(jobs) > 0 {
		return &InUseError{Jobs: jobs}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM storage_accounts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RecordTest(ctx context.Context, id string, ok bool, message string) error {
	v := 0
	if ok {
		v = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE storage_accounts SET last_test_at=?, last_test_ok=?, last_test_message=? WHERE id=?`,
		domain.FormatTime(s.now()), v, message, id)
	return err
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/accounts && go test ./internal/accounts/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/accounts
git commit -m "feat(accounts): multi-account store with encrypted secrets and in-use protection"
```

---

### Task 4: Provider S3 dan R2

**Files:**
- Create: `internal/storage/objstore/objstore.go`
- Test: `internal/storage/objstore/objstore_test.go`, `internal/storage/objstore/integration_test.go`
- Modify: `internal/accounts/factory.go`

- [ ] **Step 1: Dependensi**

```bash
go get github.com/aws/aws-sdk-go-v2 github.com/aws/aws-sdk-go-v2/credentials github.com/aws/aws-sdk-go-v2/service/s3 github.com/aws/aws-sdk-go-v2/feature/s3/manager github.com/aws/smithy-go
```

- [ ] **Step 2: Test unit (gagal dulu)**

`internal/storage/objstore/objstore_test.go`:
```go
package objstore

import (
	"testing"

	"vaultory/internal/storage"
)

func keys() storage.Secrets { return storage.Secrets{AccessKey: "AK", SecretKey: "SK"} }

func TestFullKey(t *testing.T) {
	cases := []struct{ prefix, key, want string }{
		{"", "a/b.zip", "a/b.zip"},
		{"backups", "a/b.zip", "backups/a/b.zip"},
		{"/backups/", "a.zip", "backups/a.zip"},
	}
	for _, c := range cases {
		p := &Provider{prefix: storage.JoinKey(c.prefix)}
		if got := p.fullKey(c.key); got != c.want {
			t.Errorf("fullKey(%q,%q) = %q, want %q", c.prefix, c.key, got, c.want)
		}
	}
}

func TestStripPrefix(t *testing.T) {
	p := &Provider{prefix: "backups"}
	if got := p.stripPrefix("backups/a/b.zip"); got != "a/b.zip" {
		t.Errorf("got %q", got)
	}
	p2 := &Provider{}
	if got := p2.stripPrefix("a.zip"); got != "a.zip" {
		t.Errorf("got %q", got)
	}
}

func TestNewS3Validation(t *testing.T) {
	ok := S3Config{Region: "ap-southeast-1", Bucket: "b"}
	if _, err := NewS3(ok, keys()); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	bad := []struct {
		name string
		cfg  S3Config
		sec  storage.Secrets
	}{
		{"no bucket", S3Config{Region: "r"}, keys()},
		{"no region and no endpoint", S3Config{Bucket: "b"}, keys()},
		{"no keys", ok, storage.Secrets{}},
		{"bad endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "ftp://x"}, keys()},
	}
	for _, c := range bad {
		if _, err := NewS3(c.cfg, c.sec); err == nil {
			t.Errorf("%s: expected error", c.name)
		}
	}
	// endpoint kustom (MinIO) tanpa region diperbolehkan
	if _, err := NewS3(S3Config{Bucket: "b", Endpoint: "http://127.0.0.1:9000", PathStyle: true}, keys()); err != nil {
		t.Errorf("custom endpoint without region must be allowed: %v", err)
	}
}

func TestNewR2(t *testing.T) {
	p, err := NewR2(R2Config{AccountID: "abc123", Bucket: "b"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	if p.endpoint != "https://abc123.r2.cloudflarestorage.com" {
		t.Fatalf("endpoint = %s", p.endpoint)
	}
	for _, id := range []string{"", "bad/id", "a b", "a.b"} {
		if _, err := NewR2(R2Config{AccountID: id, Bucket: "b"}, keys()); err == nil {
			t.Errorf("account id %q must be rejected", id)
		}
	}
	if _, err := NewR2(R2Config{AccountID: "abc", Bucket: ""}, keys()); err == nil {
		t.Error("missing bucket must be rejected")
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/objstore/ -v`
Expected: FAIL (`undefined: Provider`)

- [ ] **Step 4: Implementasi**

`internal/storage/objstore/objstore.go`:
```go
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
}

var accountIDRe = regexp.MustCompile(`^[A-Za-z0-9]+$`)

func NewS3(c S3Config, sec storage.Secrets) (*Provider, error) {
	if c.Bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	if c.Region == "" && c.Endpoint == "" {
		return nil, errors.New("s3: region is required")
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("s3: endpoint must be an http(s) URL")
		}
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	return newProvider(region, c.Endpoint, c.PathStyle, c.Bucket, c.Prefix, sec)
}

func NewR2(c R2Config, sec storage.Secrets) (*Provider, error) {
	if !accountIDRe.MatchString(c.AccountID) {
		return nil, errors.New("r2: account_id is required and must be alphanumeric")
	}
	if c.Bucket == "" {
		return nil, errors.New("r2: bucket is required")
	}
	return newProvider("auto", fmt.Sprintf("https://%s.r2.cloudflarestorage.com", c.AccountID), false, c.Bucket, c.Prefix, sec)
}

func newProvider(region, endpoint string, pathStyle bool, bucket, prefix string, sec storage.Secrets) (*Provider, error) {
	if sec.AccessKey == "" || sec.SecretKey == "" {
		return nil, errors.New("access key and secret key are required")
	}
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("invalid prefix: %w", err)
	}
	httpClient := &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         storage.SafeDialer(15 * time.Second).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     60 * time.Second,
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
	up := manager.NewUploader(p.client, func(u *manager.Uploader) {
		u.PartSize = 16 << 20
		u.Concurrency = 3
	})
	_, err = up.Upload(ctx, &s3.PutObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(p.fullKey(k)),
		Body:   storage.CtxReader(ctx, r),
	})
	return err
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
```

- [ ] **Step 5: Test integrasi (MinIO) — build tag**

`internal/storage/objstore/integration_test.go`:
```go
//go:build integration

package objstore

import (
	"context"
	"os"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

// Jalankan: docker run -p 9000:9000 -e MINIO_ROOT_USER=minio -e MINIO_ROOT_PASSWORD=minio12345 minio/minio server /data
// lalu buat bucket "vaultory-test" (mc mb) dan set:
//   VAULTORY_TEST_S3_ENDPOINT=http://127.0.0.1:9000 VAULTORY_TEST_S3_KEY=minio VAULTORY_TEST_S3_SECRET=minio12345
func TestMinIORoundTrip(t *testing.T) {
	endpoint := os.Getenv("VAULTORY_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("VAULTORY_TEST_S3_ENDPOINT not set")
	}
	p, err := NewS3(S3Config{Bucket: "vaultory-test", Endpoint: endpoint, PathStyle: true, Prefix: "it"},
		storage.Secrets{AccessKey: os.Getenv("VAULTORY_TEST_S3_KEY"), SecretKey: os.Getenv("VAULTORY_TEST_S3_SECRET")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	obj, err := p.Stat(ctx, "job/x.zip")
	if err != nil || obj.Size != 5 {
		t.Fatalf("stat %+v %v", obj, err)
	}
	list, _ := p.List(ctx, "job")
	if len(list) != 1 || list[0].Key != "job/x.zip" {
		t.Fatalf("list %+v", list)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "job/x.zip"); err != storage.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
```
Catatan: endpoint `127.0.0.1` lolos `SafeDialer` karena loopback diizinkan.

- [ ] **Step 6: Daftarkan di factory**

Edit `internal/accounts/factory.go`: tambahkan import `"vaultory/internal/storage/objstore"` dan dua case sebelum `}` penutup switch:
```go
	case ProviderS3:
		var c objstore.S3Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return objstore.NewS3(c, a.Secrets)
	case ProviderR2:
		var c objstore.R2Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return objstore.NewR2(c, a.Secrets)
```
Tambahkan test di `factory_test.go`:
```go
func TestFactoryBuildsS3AndR2(t *testing.T) {
	f := NewFactory()
	sec := storage.Secrets{AccessKey: "a", SecretKey: "b"}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderS3, Config: raw(`{"region":"us-east-1","bucket":"b"}`), Secrets: sec}); err != nil {
		t.Fatalf("s3: %v", err)
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderR2, Config: raw(`{"account_id":"abc","bucket":"b"}`), Secrets: sec}); err != nil {
		t.Fatalf("r2: %v", err)
	}
	if _, err := f.Build(context.Background(), Account{Provider: ProviderS3, Config: raw(`{"region":"us-east-1","bucket":"b"}`)}); err == nil {
		t.Fatal("s3 without keys must fail")
	}
}
```

- [ ] **Step 7: Jalankan test**

Run: `gofmt -w internal && go test ./internal/storage/... ./internal/accounts/ -v`
Expected: PASS. Bila field `RequestChecksumCalculation` tidak dikenali oleh versi SDK yang ter-resolve, jalankan `go get github.com/aws/aws-sdk-go-v2@latest github.com/aws/aws-sdk-go-v2/service/s3@latest` lalu ulangi.

- [ ] **Step 8: Commit**

```bash
git add internal go.mod go.sum
git commit -m "feat(storage/objstore): s3 and r2 provider with multipart upload"
```

---

### Task 5: Provider SFTP (+ pemindai host key)

**Files:**
- Create: `internal/storage/sftp/sftp.go`
- Test: `internal/storage/sftp/sftp_test.go`
- Modify: `internal/accounts/factory.go`

- [ ] **Step 1: Dependensi**

Run: `GOTOOLCHAIN=local go get golang.org/x/crypto@v0.55.0 github.com/pkg/sftp@v1.13.13 && GOTOOLCHAIN=local go mod tidy`

Catatan: versi di-pin (`golang.org/x/crypto@v0.55.0 github.com/pkg/sftp@v1.13.13`) agar `go get` tidak menaikkan direktif `go` di `go.mod` (versi terbaru x/crypto mensyaratkan Go 1.26). Direktif harus tetap `go 1.25.5`; periksa `git diff go.mod` setelah tidy dan pulihkan bila berubah.

- [ ] **Step 2: Test (gagal dulu)**

Test memakai server SFTP in-process (library `pkg/sftp` + `x/crypto/ssh`). Path server memakai filesystem sebenarnya, jadi test dilewati di Windows; jalankan di Linux/CI.

`internal/storage/sftp/sftp_test.go`:
```go
package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"vaultory/internal/storage"
)

func TestConfigValidation(t *testing.T) {
	pw := storage.Secrets{Password: "x"}
	good := Config{Host: "h", Port: 22, Username: "u", RemoteDir: "/backups", Auth: "password", HostKeyFingerprint: "SHA256:abc"}
	if _, err := New(good, pw); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*Config, *storage.Secrets){
		"no host":           func(c *Config, _ *storage.Secrets) { c.Host = "" },
		"bad port":          func(c *Config, _ *storage.Secrets) { c.Port = 0 },
		"no user":           func(c *Config, _ *storage.Secrets) { c.Username = "" },
		"relative dir":      func(c *Config, _ *storage.Secrets) { c.RemoteDir = "backups" },
		"bad auth":          func(c *Config, _ *storage.Secrets) { c.Auth = "kerberos" },
		"password missing":  func(_ *Config, s *storage.Secrets) { s.Password = "" },
		"key missing":       func(c *Config, s *storage.Secrets) { c.Auth = "key"; s.Password = "" },
	}
	for name, mut := range cases {
		c, s := good, pw
		mut(&c, &s)
		if _, err := New(c, s); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestPrivateKeyParsing(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, _ := ssh.MarshalPrivateKey(priv, "")
	pemBytes := string(pem.EncodeToMemory(blk))
	cfg := Config{Host: "h", Port: 22, Username: "u", RemoteDir: "/b", Auth: "key"}
	if _, err := New(cfg, storage.Secrets{PrivateKey: pemBytes}); err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}
	if _, err := New(cfg, storage.Secrets{PrivateKey: "not a key"}); err == nil {
		t.Fatal("garbage key must be rejected at construction")
	}
}

type testServer struct {
	addr        string
	port        int
	fingerprint string
}

func startServer(t *testing.T, user, pass string) testServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == user && string(p) == pass {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(conn, cfg)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return testServer{addr: "127.0.0.1", port: port, fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}
}

func serveConn(conn net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, in, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range in {
				ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
				req.Reply(ok, nil)
				if ok {
					if srv, err := pkgsftp.NewServer(ch); err == nil {
						srv.Serve()
					}
					ch.Close()
				}
			}
		}()
	}
}

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("in-process sftp server uses native paths; run on Linux/CI")
	}
}

func newProv(t *testing.T, srv testServer, fp string) (*Provider, string) {
	t.Helper()
	dir := filepath.ToSlash(t.TempDir())
	p, err := New(Config{Host: srv.addr, Port: srv.port, Username: "bob", RemoteDir: dir, Auth: "password", HostKeyFingerprint: fp},
		storage.Secrets{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func TestScanHostKey(t *testing.T) {
	skipOnWindows(t)
	srv := startServer(t, "bob", "pw")
	fp, err := ScanHostKey(context.Background(), srv.addr, srv.port)
	if err != nil || fp != srv.fingerprint {
		t.Fatalf("fp = %q err=%v, want %q", fp, err, srv.fingerprint)
	}
}

func TestUnknownAndMismatchedHostKeyRejected(t *testing.T) {
	skipOnWindows(t)
	srv := startServer(t, "bob", "pw")
	p, _ := newProv(t, srv, "")
	var hk *storage.HostKeyError
	if err := p.Test(context.Background()); !errors.As(err, &hk) || hk.Fingerprint != srv.fingerprint || hk.Mismatch {
		t.Fatalf("unknown host key: %v", err)
	}
	p2, _ := newProv(t, srv, "SHA256:WRONG")
	if err := p2.Test(context.Background()); !errors.As(err, &hk) || !hk.Mismatch {
		t.Fatalf("mismatch: %v", err)
	}
}

func TestRoundTrip(t *testing.T) {
	skipOnWindows(t)
	srv := startServer(t, "bob", "pw")
	p, _ := newProv(t, srv, srv.fingerprint)
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	obj, err := p.Stat(ctx, "db-a/job/x.zip")
	if err != nil || obj.Size != 5 {
		t.Fatalf("stat %+v %v", obj, err)
	}
	list, err := p.List(ctx, "db-a")
	if err != nil || len(list) != 1 || list[0].Key != "db-a/job/x.zip" {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "db-a/job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := p.Upload(ctx, "../escape.zip", strings.NewReader("x"), 1); err == nil {
		t.Fatal("traversal must be rejected")
	}
}

func TestWrongPasswordFails(t *testing.T) {
	skipOnWindows(t)
	srv := startServer(t, "bob", "pw")
	dir := filepath.ToSlash(t.TempDir())
	p, _ := New(Config{Host: srv.addr, Port: srv.port, Username: "bob", RemoteDir: dir, Auth: "password", HostKeyFingerprint: srv.fingerprint},
		storage.Secrets{Password: "nope"})
	if err := p.Test(context.Background()); err == nil {
		t.Fatal("wrong password must fail")
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/sftp/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 4: Implementasi**

`internal/storage/sftp/sftp.go`:
```go
// Package sftp mengimplementasikan provider SFTP dengan verifikasi host key wajib.
package sftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"vaultory/internal/storage"
)

type Config struct {
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	RemoteDir          string `json:"remote_dir"`
	Auth               string `json:"auth"` // "password" | "key"
	HostKeyFingerprint string `json:"host_key_fingerprint"`
}

type Provider struct {
	cfg     Config
	auth    []ssh.AuthMethod
	timeout time.Duration
}

func New(cfg Config, sec storage.Secrets) (*Provider, error) {
	if cfg.Host == "" || cfg.Username == "" {
		return nil, errors.New("sftp: host and username are required")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("sftp: port out of range")
	}
	if !strings.HasPrefix(cfg.RemoteDir, "/") {
		return nil, errors.New("sftp: remote_dir must be an absolute path")
	}
	cfg.RemoteDir = path.Clean(cfg.RemoteDir)
	var auth []ssh.AuthMethod
	switch cfg.Auth {
	case "password":
		if sec.Password == "" {
			return nil, errors.New("sftp: password is required")
		}
		auth = []ssh.AuthMethod{ssh.Password(sec.Password)}
	case "key":
		if sec.PrivateKey == "" {
			return nil, errors.New("sftp: private key is required")
		}
		var signer ssh.Signer
		var err error
		if sec.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(sec.PrivateKey), []byte(sec.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(sec.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("sftp: invalid private key: %w", err)
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	default:
		return nil, errors.New(`sftp: auth must be "password" or "key"`)
	}
	return &Provider{cfg: cfg, auth: auth, timeout: 15 * time.Second}, nil
}

func (p *Provider) hostKeyCallback(hostname string, remote net.Addr, key ssh.PublicKey) error {
	fp := ssh.FingerprintSHA256(key)
	if p.cfg.HostKeyFingerprint == "" {
		return &storage.HostKeyError{Fingerprint: fp}
	}
	if fp != p.cfg.HostKeyFingerprint {
		return &storage.HostKeyError{Fingerprint: fp, Mismatch: true}
	}
	return nil
}

func dialSSH(ctx context.Context, host string, port int, cfg *ssh.ClientConfig, timeout time.Duration) (*ssh.Client, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := storage.SafeDialer(timeout).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// ScanHostKey terhubung hanya untuk membaca host key server dan mengembalikan fingerprint SHA256 (untuk dikonfirmasi user).
func ScanHostKey(ctx context.Context, host string, port int) (string, error) {
	var captured string
	errCaptured := errors.New("host key captured")
	cfg := &ssh.ClientConfig{
		User: "vaultory-scan",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			captured = ssh.FingerprintSHA256(key)
			return errCaptured
		},
		Timeout: 10 * time.Second,
	}
	c, err := dialSSH(ctx, host, port, cfg, 10*time.Second)
	if c != nil {
		c.Close()
	}
	if captured != "" {
		return captured, nil
	}
	if err == nil {
		err = errors.New("no host key received")
	}
	return "", err
}

func (p *Provider) clientConfig() *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:            p.cfg.Username,
		Auth:            p.auth,
		HostKeyCallback: p.hostKeyCallback,
		Timeout:         p.timeout,
	}
}

func (p *Provider) connect(ctx context.Context) (*pkgsftp.Client, func(), error) {
	sc, err := dialSSH(ctx, p.cfg.Host, p.cfg.Port, p.clientConfig(), p.timeout)
	if err != nil {
		var hk *storage.HostKeyError
		if errors.As(err, &hk) {
			return nil, nil, hk
		}
		return nil, nil, err
	}
	cl, err := pkgsftp.NewClient(sc)
	if err != nil {
		sc.Close()
		return nil, nil, err
	}
	return cl, func() { cl.Close(); sc.Close() }, nil
}

func (p *Provider) remote(key string) (string, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", err
	}
	return path.Join(p.cfg.RemoteDir, k), nil
}

func (p *Provider) Test(ctx context.Context) error {
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := c.MkdirAll(p.cfg.RemoteDir); err != nil {
		return fmt.Errorf("cannot create remote_dir: %w", err)
	}
	probe := path.Join(p.cfg.RemoteDir, ".vaultory-probe")
	f, err := c.Create(probe)
	if err != nil {
		return fmt.Errorf("remote_dir is not writable: %w", err)
	}
	f.Close()
	return c.Remove(probe)
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	full, err := p.remote(key)
	if err != nil {
		return err
	}
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := c.MkdirAll(path.Dir(full)); err != nil {
		return err
	}
	tmp := full + ".partial"
	f, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		f.Close()
		c.Remove(tmp)
		return err
	}
	n, err := io.Copy(f, storage.CtxReader(ctx, r))
	if err != nil {
		return fail(err)
	}
	if size >= 0 && n != size {
		return fail(fmt.Errorf("sftp: wrote %d bytes, expected %d", n, size))
	}
	if err := f.Close(); err != nil {
		c.Remove(tmp)
		return err
	}
	if err := c.PosixRename(tmp, full); err != nil {
		c.Remove(full)
		if err2 := c.Rename(tmp, full); err2 != nil {
			c.Remove(tmp)
			return err2
		}
	}
	return nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	full, err := p.remote(key)
	if err != nil {
		return storage.Object{}, err
	}
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return storage.Object{}, err
	}
	defer closeFn()
	st, err := c.Stat(full)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && st.IsDir()) {
		return storage.Object{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.Object{}, err
	}
	return storage.Object{Key: key, Size: st.Size(), ModTime: st.ModTime()}, nil
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	full, err := p.remote(key)
	if err != nil {
		return err
	}
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := c.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	root := p.cfg.RemoteDir
	if pre != "" {
		root = path.Join(root, pre)
	}
	if _, err := c.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []storage.Object
	w := c.Walk(root)
	for w.Step() {
		if w.Err() != nil {
			continue
		}
		st := w.Stat()
		if st.IsDir() || strings.HasSuffix(w.Path(), ".partial") || path.Base(w.Path()) == ".vaultory-probe" {
			continue
		}
		out = append(out, storage.Object{Key: strings.TrimPrefix(w.Path(), p.cfg.RemoteDir+"/"), Size: st.Size(), ModTime: st.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
```

- [ ] **Step 5: Daftarkan di factory**

Edit `internal/accounts/factory.go`: import `"vaultory/internal/storage/sftp"` dan tambah case:
```go
	case ProviderSFTP:
		var c sftp.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return sftp.New(c, a.Secrets)
```

- [ ] **Step 6: Jalankan test**

Run: `gofmt -w internal && go vet ./internal/storage/sftp/ && go test ./internal/storage/sftp/ ./internal/accounts/ -v`
Expected: PASS (test jaringan SKIP di Windows; jalankan di Linux/CI untuk hasil penuh).

- [ ] **Step 7: Commit**

```bash
git add internal go.mod go.sum
git commit -m "feat(storage/sftp): sftp provider with mandatory host key verification and scanner"
```

---

### Task 6: Provider FTP/FTPS

**Files:**
- Create: `internal/storage/ftp/ftp.go`
- Test: `internal/storage/ftp/ftp_test.go`, `internal/storage/ftp/integration_test.go`
- Modify: `internal/accounts/factory.go`

- [ ] **Step 1: Dependensi**

Run: `GOTOOLCHAIN=local go get github.com/secsy/goftp`

Catatan: dependensi tidak boleh mengubah direktif `go` di `go.mod` (tetap `go 1.25.5`). Jalankan dengan `GOTOOLCHAIN=local`, pin versi yang kompatibel bila perlu (`go get pkg@vX.Y.Z`), dan periksa `git diff go.mod` setelah `go mod tidy`.

Kriteria penerimaan library (spike singkat sebelum lanjut): mendukung FTPS explicit/implicit, passive mode, `Rename`, `Stat`, `ReadDir`, `Delete`. Bila `goftp` gagal salah satunya saat kompilasi atau test integrasi (Step 5), pilih library lain yang lolos dan ubah **hanya** file `ftp.go` (antarmuka `storage.Provider` tidak berubah).

- [ ] **Step 2: Test unit (gagal dulu)**

`internal/storage/ftp/ftp_test.go`:
```go
package ftp

import (
	"testing"

	"vaultory/internal/storage"
)

func TestConfigValidation(t *testing.T) {
	pw := storage.Secrets{Password: "x"}
	good := Config{Host: "ftp.local", Port: 21, Username: "u", RemoteDir: "/backups", TLSMode: "explicit"}
	if _, err := New(good, pw); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*Config, *storage.Secrets){
		"no host":       func(c *Config, _ *storage.Secrets) { c.Host = "" },
		"bad port":      func(c *Config, _ *storage.Secrets) { c.Port = 70000 },
		"no user":       func(c *Config, _ *storage.Secrets) { c.Username = "" },
		"relative dir":  func(c *Config, _ *storage.Secrets) { c.RemoteDir = "backups" },
		"bad tls mode":  func(c *Config, _ *storage.Secrets) { c.TLSMode = "starttls" },
		"no password":   func(_ *Config, s *storage.Secrets) { s.Password = "" },
	}
	for name, mut := range cases {
		c, s := good, pw
		mut(&c, &s)
		if _, err := New(c, s); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	plain := good
	plain.TLSMode = "none"
	if _, err := New(plain, pw); err != nil {
		t.Fatalf("plain FTP must be allowed (with warning in UI): %v", err)
	}
	if got, _ := New(plain, pw); !got.Insecure() {
		t.Fatal("tls_mode none must report Insecure()")
	}
}

func TestRemotePath(t *testing.T) {
	p, _ := New(Config{Host: "h", Port: 21, Username: "u", RemoteDir: "/backups/", TLSMode: "none"}, storage.Secrets{Password: "x"})
	got, err := p.remote("db-a/x.zip")
	if err != nil || got != "/backups/db-a/x.zip" {
		t.Fatalf("remote = %q %v", got, err)
	}
	if _, err := p.remote("../x"); err == nil {
		t.Fatal("traversal must be rejected")
	}
}

func TestDirsToCreate(t *testing.T) {
	got := dirChain("/backups", "/backups/db-a/job/x.zip")
	want := []string{"/backups", "/backups/db-a", "/backups/db-a/job"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/ftp/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 4: Implementasi**

`internal/storage/ftp/ftp.go`:
```go
// Package ftp mengimplementasikan provider FTP/FTPS (explicit dan implicit TLS).
package ftp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/secsy/goftp"

	"vaultory/internal/storage"
)

type Config struct {
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Username      string `json:"username"`
	RemoteDir     string `json:"remote_dir"`
	TLSMode       string `json:"tls_mode"`        // "none" | "explicit" | "implicit"
	TLSSkipVerify bool   `json:"tls_skip_verify"` // untuk sertifikat self-signed
}

type Provider struct {
	cfg Config
	pw  string
}

func New(cfg Config, sec storage.Secrets) (*Provider, error) {
	if cfg.Host == "" || cfg.Username == "" {
		return nil, errors.New("ftp: host and username are required")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("ftp: port out of range")
	}
	if !strings.HasPrefix(cfg.RemoteDir, "/") {
		return nil, errors.New("ftp: remote_dir must be an absolute path")
	}
	switch cfg.TLSMode {
	case "none", "explicit", "implicit":
	default:
		return nil, errors.New(`ftp: tls_mode must be "none", "explicit" or "implicit"`)
	}
	if sec.Password == "" {
		return nil, errors.New("ftp: password is required")
	}
	cfg.RemoteDir = path.Clean(cfg.RemoteDir)
	return &Provider{cfg: cfg, pw: sec.Password}, nil
}

// Insecure true bila kredensial dan data dikirim tanpa enkripsi (UI wajib menampilkan peringatan).
func (p *Provider) Insecure() bool { return p.cfg.TLSMode == "none" }

func (p *Provider) remote(key string) (string, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", err
	}
	return path.Join(p.cfg.RemoteDir, k), nil
}

// dirChain mengembalikan direktori dari root hingga induk file target, berurutan.
func dirChain(root, file string) []string {
	out := []string{root}
	rel := strings.TrimPrefix(path.Dir(file), root)
	cur := root
	for _, seg := range strings.Split(strings.Trim(rel, "/"), "/") {
		if seg == "" {
			continue
		}
		cur = path.Join(cur, seg)
		out = append(out, cur)
	}
	return out
}

func (p *Provider) connect() (*goftp.Client, error) {
	cfg := goftp.Config{
		User:               p.cfg.Username,
		Password:           p.pw,
		ConnectionsPerHost: 1,
		Timeout:            20 * time.Second,
	}
	switch p.cfg.TLSMode {
	case "explicit":
		cfg.TLSMode = goftp.TLSExplicit
	case "implicit":
		cfg.TLSMode = goftp.TLSImplicit
	}
	if p.cfg.TLSMode != "none" {
		cfg.TLSConfig = &tls.Config{ServerName: p.cfg.Host, InsecureSkipVerify: p.cfg.TLSSkipVerify}
	}
	addr := net.JoinHostPort(p.cfg.Host, strconv.Itoa(p.cfg.Port))
	return goftp.DialConfig(cfg, addr)
}

// do menjalankan operasi dan menutup koneksi bila ctx dibatalkan (goftp tidak mendukung context).
func (p *Provider) do(ctx context.Context, fn func(c *goftp.Client) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := p.connect()
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- fn(c) }()
	select {
	case err := <-done:
		c.Close()
		return err
	case <-ctx.Done():
		c.Close()
		return ctx.Err()
	}
}

func isNotExist(err error) bool {
	var fe goftp.Error
	if errors.As(err, &fe) {
		return fe.Code() == 550
	}
	return errors.Is(err, os.ErrNotExist)
}

func mkdirAll(c *goftp.Client, dirs []string) error {
	for _, d := range dirs {
		if _, err := c.Stat(d); err == nil {
			continue
		}
		if _, err := c.Mkdir(d); err != nil {
			if _, serr := c.Stat(d); serr != nil {
				return fmt.Errorf("mkdir %s: %w", d, err)
			}
		}
	}
	return nil
}

func (p *Provider) Test(ctx context.Context) error {
	return p.do(ctx, func(c *goftp.Client) error {
		if err := mkdirAll(c, dirChain(p.cfg.RemoteDir, path.Join(p.cfg.RemoteDir, "x"))); err != nil {
			return err
		}
		probe := path.Join(p.cfg.RemoteDir, ".vaultory-probe")
		if err := c.Store(probe, strings.NewReader("ok")); err != nil {
			return fmt.Errorf("remote_dir is not writable: %w", err)
		}
		return c.Delete(probe)
	})
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	full, err := p.remote(key)
	if err != nil {
		return err
	}
	return p.do(ctx, func(c *goftp.Client) error {
		if err := mkdirAll(c, dirChain(p.cfg.RemoteDir, full)); err != nil {
			return err
		}
		tmp := full + ".partial"
		if err := c.Store(tmp, storage.CtxReader(ctx, r)); err != nil {
			c.Delete(tmp)
			return err
		}
		if size >= 0 {
			st, err := c.Stat(tmp)
			if err != nil || st.Size() != size {
				c.Delete(tmp)
				if err == nil {
					err = fmt.Errorf("ftp: remote size %d, expected %d", st.Size(), size)
				}
				return err
			}
		}
		c.Delete(full) // beberapa server menolak rename ke nama yang sudah ada
		if err := c.Rename(tmp, full); err != nil {
			c.Delete(tmp)
			return err
		}
		return nil
	})
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	full, err := p.remote(key)
	if err != nil {
		return storage.Object{}, err
	}
	var obj storage.Object
	err = p.do(ctx, func(c *goftp.Client) error {
		st, err := c.Stat(full)
		if err != nil {
			if isNotExist(err) {
				return storage.ErrNotFound
			}
			return err
		}
		if st.IsDir() {
			return storage.ErrNotFound
		}
		obj = storage.Object{Key: key, Size: st.Size(), ModTime: st.ModTime()}
		return nil
	})
	return obj, err
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	full, err := p.remote(key)
	if err != nil {
		return err
	}
	return p.do(ctx, func(c *goftp.Client) error {
		if err := c.Delete(full); err != nil && !isNotExist(err) {
			return err
		}
		return nil
	})
}

func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	root := p.cfg.RemoteDir
	if pre != "" {
		root = path.Join(root, pre)
	}
	var out []storage.Object
	err = p.do(ctx, func(c *goftp.Client) error {
		var walk func(dir string) error
		walk = func(dir string) error {
			entries, err := c.ReadDir(dir)
			if err != nil {
				if isNotExist(err) {
					return nil
				}
				return err
			}
			for _, e := range entries {
				full := path.Join(dir, e.Name())
				switch {
				case e.IsDir():
					if err := walk(full); err != nil {
						return err
					}
				case strings.HasSuffix(e.Name(), ".partial"), e.Name() == ".vaultory-probe":
				default:
					out = append(out, storage.Object{Key: strings.TrimPrefix(full, p.cfg.RemoteDir+"/"), Size: e.Size(), ModTime: e.ModTime()})
				}
			}
			return nil
		}
		return walk(root)
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}
```
Bila API `goftp` yang ter-resolve berbeda (mis. nama konstanta TLS atau tipe `goftp.Error`), sesuaikan hanya baris yang bermasalah; perilaku yang diuji tidak berubah.

- [ ] **Step 5: Test integrasi (opsional, Docker)**

`internal/storage/ftp/integration_test.go`:
```go
//go:build integration

package ftp

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

// Jalankan server uji, mis.:
//   docker run -d -p 2121:21 -p 30000-30009:30000-30009 -e PUBLICHOST=127.0.0.1 -e FTP_USER_NAME=bob -e FTP_USER_PASS=pw -e FTP_USER_HOME=/home/bob stilliard/pure-ftpd
// Set VAULTORY_TEST_FTP_ADDR=127.0.0.1:2121
func TestFTPRoundTrip(t *testing.T) {
	addr := os.Getenv("VAULTORY_TEST_FTP_ADDR")
	if addr == "" {
		t.Skip("VAULTORY_TEST_FTP_ADDR not set")
	}
	host, portStr, _ := strings.Cut(addr, ":")
	port, _ := strconv.Atoi(portStr)
	p, err := New(Config{Host: host, Port: port, Username: "bob", RemoteDir: "/home/bob/vaultory-it", TLSMode: "none"}, storage.Secrets{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	obj, err := p.Stat(ctx, "job/x.zip")
	if err != nil || obj.Size != 5 {
		t.Fatalf("stat %+v %v", obj, err)
	}
	list, _ := p.List(ctx, "job")
	if len(list) != 1 {
		t.Fatalf("list %+v", list)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "job/x.zip"); err != storage.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
```

- [ ] **Step 6: Daftarkan di factory**

Edit `internal/accounts/factory.go`: import `"vaultory/internal/storage/ftp"` dan tambah case:
```go
	case ProviderFTP:
		var c ftp.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return ftp.New(c, a.Secrets)
```

- [ ] **Step 7: Jalankan test**

Run: `gofmt -w internal && go test ./internal/storage/ftp/ ./internal/accounts/ -v`
Expected: PASS (test unit). Jalankan test integrasi dengan `go test -tags integration ./internal/storage/ftp/ -v` bila server uji tersedia.

- [ ] **Step 8: Commit**

```bash
git add internal go.mod go.sum
git commit -m "feat(storage/ftp): ftp/ftps provider (explicit and implicit tls)"
```

---

### Task 7: Provider Google Drive dan helper OAuth

**Files:**
- Create: `internal/storage/gdrive/gdrive.go`
- Test: `internal/storage/gdrive/gdrive_test.go`
- Modify: `internal/accounts/factory.go`

- [ ] **Step 1: Dependensi**

Run: `GOTOOLCHAIN=local go get google.golang.org/api/drive/v3 google.golang.org/api/option golang.org/x/oauth2 golang.org/x/oauth2/google`

Catatan: dependensi tidak boleh mengubah direktif `go` di `go.mod` (tetap `go 1.25.5`). Jalankan dengan `GOTOOLCHAIN=local`, pin versi yang kompatibel bila perlu (`go get pkg@vX.Y.Z`), dan periksa `git diff go.mod` setelah `go mod tidy`.

- [ ] **Step 2: Test unit (gagal dulu)**

`internal/storage/gdrive/gdrive_test.go`:
```go
package gdrive

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func TestNewValidation(t *testing.T) {
	sec := storage.Secrets{ClientSecret: "cs"}
	if _, err := New(Config{ClientID: "cid"}, sec); err != nil {
		t.Fatalf("valid config rejected (refresh token is not required at construction): %v", err)
	}
	if _, err := New(Config{}, sec); err == nil {
		t.Error("missing client_id must fail")
	}
	if _, err := New(Config{ClientID: "cid"}, storage.Secrets{}); err == nil {
		t.Error("missing client_secret must fail")
	}
	if _, err := New(Config{ClientID: "cid", FolderName: "a/b"}, sec); err == nil {
		t.Error("folder_name with slash must fail")
	}
	p, _ := New(Config{ClientID: "cid"}, sec)
	if p.cfg.FolderName != "Vaultory" {
		t.Errorf("default folder name = %q", p.cfg.FolderName)
	}
}

func TestNotAuthorizedWithoutRefreshToken(t *testing.T) {
	p, _ := New(Config{ClientID: "cid"}, storage.Secrets{ClientSecret: "cs"})
	err := p.Test(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("got %v", err)
	}
}

func TestAuthCodeURL(t *testing.T) {
	cfg := OAuthConfig("cid", "cs", "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback")
	u, err := url.Parse(AuthCodeURL(cfg, "state-123"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "cid" || q.Get("state") != "state-123" || q.Get("access_type") != "offline" ||
		q.Get("prompt") != "consent" || q.Get("scope") != "https://www.googleapis.com/auth/drive.file" {
		t.Fatalf("auth url query wrong: %v", q)
	}
}

func TestEscapeQuery(t *testing.T) {
	if got := escape(`it's a \ test`); got != `it\'s a \\ test` {
		t.Fatalf("escape = %q", got)
	}
}

func TestSplitKey(t *testing.T) {
	dir, name, err := splitKey("db-a/job/x.zip")
	if err != nil || dir != "db-a/job" || name != "x.zip" {
		t.Fatalf("got %q %q %v", dir, name, err)
	}
	dir, name, _ = splitKey("x.zip")
	if dir != "" || name != "x.zip" {
		t.Fatalf("got %q %q", dir, name)
	}
	if _, _, err := splitKey("../x"); err == nil {
		t.Fatal("traversal must fail")
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/storage/gdrive/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 4: Implementasi**

`internal/storage/gdrive/gdrive.go`:
```go
// Package gdrive menyimpan artifact di Google Drive (scope drive.file).
//
// Dengan scope drive.file aplikasi hanya melihat file/folder yang ia buat sendiri, sehingga Vaultory
// membuat folder level-atas (default "Vaultory") di My Drive dan menaruh semuanya di bawahnya.
package gdrive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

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
)

type Config struct {
	ClientID   string `json:"client_id"`
	FolderName string `json:"folder_name"`
}

func OAuthConfig(clientID, clientSecret, redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: clientID, ClientSecret: clientSecret, Endpoint: google.Endpoint,
		RedirectURL: redirectURL, Scopes: []string{Scope},
	}
}

// AuthCodeURL meminta refresh token (offline) dan memaksa layar persetujuan agar refresh token selalu diberikan.
func AuthCodeURL(cfg *oauth2.Config, state string) string {
	return cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
}

type Provider struct {
	cfg Config
	sec storage.Secrets

	mu     sync.Mutex
	svc    *drive.Service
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
	return &Provider{cfg: cfg, sec: sec}, nil
}

func escape(s string) string { return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) }

func splitKey(key string) (dir, name string, err error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", "", err
	}
	dir, name = path.Split(k)
	return strings.TrimSuffix(dir, "/"), name, nil
}

// service membuat klien Drive sekali dan memakainya ulang; token source memakai context.Background
// agar refresh token tidak ikut gagal saat context sebuah request dibatalkan.
func (p *Provider) service() (*drive.Service, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.svc != nil {
		return p.svc, nil
	}
	if p.sec.RefreshToken == "" {
		return nil, errNotAuthorized
	}
	ts := OAuthConfig(p.cfg.ClientID, p.sec.ClientSecret, "").TokenSource(context.Background(), &oauth2.Token{RefreshToken: p.sec.RefreshToken})
	svc, err := drive.NewService(context.Background(), option.WithTokenSource(ts))
	if err != nil {
		return nil, err
	}
	p.svc = svc
	return svc, nil
}

func (p *Provider) findChild(ctx context.Context, svc *drive.Service, parentID, name string, folder bool) (*drive.File, error) {
	q := fmt.Sprintf("name = '%s' and '%s' in parents and trashed = false", escape(name), escape(parentID))
	if folder {
		q += " and mimeType = '" + folderMime + "'"
	} else {
		q += " and mimeType != '" + folderMime + "'"
	}
	res, err := svc.Files.List().Q(q).Fields("files(id,name,size,modifiedTime)").PageSize(1).Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	if len(res.Files) == 0 {
		return nil, nil
	}
	return res.Files[0], nil
}

func (p *Provider) ensureFolder(ctx context.Context, svc *drive.Service, parentID, name string, create bool) (string, error) {
	f, err := p.findChild(ctx, svc, parentID, name, true)
	if err != nil {
		return "", err
	}
	if f != nil {
		return f.Id, nil
	}
	if !create {
		return "", storage.ErrNotFound
	}
	made, err := svc.Files.Create(&drive.File{Name: name, MimeType: folderMime, Parents: []string{parentID}}).Fields("id").Context(ctx).Do()
	if err != nil {
		return "", err
	}
	return made.Id, nil
}

func (p *Provider) root(ctx context.Context, svc *drive.Service, create bool) (string, error) {
	p.mu.Lock()
	cached := p.rootID
	p.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	id, err := p.ensureFolder(ctx, svc, "root", p.cfg.FolderName, create)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	p.rootID = id
	p.mu.Unlock()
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
		return fmt.Errorf("cannot access Google Drive: %w", err)
	}
	return nil
}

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
		return err
	}
	body := storage.CtxReader(ctx, r)
	opts := []googleapi.MediaOption{googleapi.ChunkSize(16 << 20)}
	existing, err := p.findChild(ctx, svc, parent, name, false)
	if err != nil {
		return err
	}
	var out *drive.File
	if existing != nil {
		out, err = svc.Files.Update(existing.Id, &drive.File{}).Media(body, opts...).Fields("id,size").Context(ctx).Do()
	} else {
		out, err = svc.Files.Create(&drive.File{Name: name, Parents: []string{parent}}).Media(body, opts...).Fields("id,size").Context(ctx).Do()
	}
	if err != nil {
		return err
	}
	if size >= 0 && out.Size != size {
		return fmt.Errorf("gdrive: remote size %d, expected %d", out.Size, size)
	}
	return nil
}

func (p *Provider) lookup(ctx context.Context, key string) (*drive.File, error) {
	dir, name, err := splitKey(key)
	if err != nil {
		return nil, err
	}
	svc, err := p.service()
	if err != nil {
		return nil, err
	}
	parent, err := p.folderFor(ctx, svc, dir, false)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, storage.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f, err := p.findChild(ctx, svc, parent, name, false)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, storage.ErrNotFound
	}
	return f, nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	f, err := p.lookup(ctx, key)
	if err != nil {
		return storage.Object{}, err
	}
	mod, _ := time.Parse(time.RFC3339, f.ModifiedTime)
	return storage.Object{Key: key, Size: f.Size, ModTime: mod}, nil
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	f, err := p.lookup(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	svc, _ := p.service()
	return svc.Files.Delete(f.Id).Context(ctx).Do()
}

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
		return nil, err
	}
	type node struct{ id, key string }
	queue := []node{{start, pre}}
	var out []storage.Object
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		token := ""
		for {
			call := svc.Files.List().Q(fmt.Sprintf("'%s' in parents and trashed = false", escape(n.id))).
				Fields("nextPageToken,files(id,name,size,modifiedTime,mimeType)").PageSize(200).Context(ctx)
			if token != "" {
				call = call.PageToken(token)
			}
			res, err := call.Do()
			if err != nil {
				return nil, err
			}
			for _, f := range res.Files {
				k := storage.JoinKey(n.key, f.Name)
				if f.MimeType == folderMime {
					queue = append(queue, node{f.Id, k})
					continue
				}
				mod, _ := time.Parse(time.RFC3339, f.ModifiedTime)
				out = append(out, storage.Object{Key: k, Size: f.Size, ModTime: mod})
			}
			if token = res.NextPageToken; token == "" {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
```

- [ ] **Step 5: Daftarkan di factory**

Edit `internal/accounts/factory.go`: import `"vaultory/internal/storage/gdrive"` dan tambah case:
```go
	case ProviderGDrive:
		var c gdrive.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		return gdrive.New(c, a.Secrets)
```

- [ ] **Step 6: Jalankan test**

Run: `gofmt -w internal && go test ./internal/storage/gdrive/ ./internal/accounts/ -v`
Expected: PASS. Uji manual (butuh akun Google; tidak otomatis): setelah Task 9 selesai, buat OAuth client (Web application) di Google Cloud Console dengan redirect URI `http://127.0.0.1:8080/api/v1/oauth/gdrive/callback`, aktifkan Drive API, buat dua akun `gdrive-1` dan `gdrive-2`, otorisasi masing-masing dengan akun Google berbeda, jalankan Test, lalu upload dan List.
Catatan untuk dokumentasi UI: aplikasi OAuth berstatus "Testing" membuat refresh token kedaluwarsa dalam 7 hari; ubah ke "In production" (atau Internal pada Workspace) agar token bertahan.

- [ ] **Step 7: Commit**

```bash
git add internal go.mod go.sum
git commit -m "feat(storage/gdrive): google drive provider with app-owned root folder and oauth helpers"
```

---

### Task 8: Service akun (validasi, test koneksi, OAuth Google Drive)

**Files:**
- Create: `internal/accounts/oauth.go`, `internal/accounts/service.go`
- Test: `internal/accounts/service_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/accounts/service_test.go`:
```go
package accounts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/storage"
)

type fakeProv struct{ err error }

func (f fakeProv) Test(context.Context) error { return f.err }
func (fakeProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (fakeProv) Stat(context.Context, string) (storage.Object, error)   { return storage.Object{}, storage.ErrNotFound }
func (fakeProv) Delete(context.Context, string) error                   { return nil }
func (fakeProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }

type fakeFactory struct {
	prov  storage.Provider
	err   error
	built []Account
}

func (f *fakeFactory) Build(ctx context.Context, a Account) (storage.Provider, error) {
	f.built = append(f.built, a)
	return f.prov, f.err
}

func newService(t *testing.T, ff *fakeFactory) *Service {
	t.Helper()
	s, _ := newStore(t)
	return NewService(s, ff)
}

func TestCreateValidatesViaFactory(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()

	if _, err := svc.Create(ctx, Input{Name: " ", Provider: ProviderLocal}); !isValidation(err) {
		t.Errorf("blank name: %v", err)
	}
	if _, err := svc.Create(ctx, Input{Name: "x", Provider: "dropbox"}); !isValidation(err) {
		t.Errorf("unknown provider: %v", err)
	}
	ff.err = errors.New("bad config")
	if _, err := svc.Create(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)}); !isValidation(err) {
		t.Errorf("factory error must surface as validation: %v", err)
	}
	ff.err = nil
	a, err := svc.Create(ctx, Input{Name: "  ok  ", Provider: ProviderLocal, Config: raw(`{}`)})
	if err != nil || a.Name != "ok" {
		t.Fatalf("create: %+v %v", a, err)
	}
}

func TestUpdateValidatesWithMergedSecrets(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, gdrive("g", "tok"))
	ff.built = nil
	if _, err := svc.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`)}); err != nil {
		t.Fatal(err)
	}
	if len(ff.built) != 1 || ff.built[0].Secrets.RefreshToken != "tok" {
		t.Fatalf("validation must use merged secrets: %+v", ff.built)
	}
}

func TestTestRecordsResult(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{err: errors.New("boom")}}
	svc := newService(t, ff)
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)})
	res, err := svc.Test(ctx, a.ID)
	if err != nil || res.OK || res.Message != "boom" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	got, _ := svc.Get(ctx, a.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestMessage != "boom" {
		t.Fatalf("not recorded: %+v", got)
	}
	ff.prov = fakeProv{}
	if res, _ := svc.Test(ctx, a.ID); !res.OK {
		t.Fatalf("expected OK: %+v", res)
	}
}

func TestTestInputDoesNotPersist(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{}}
	svc := newService(t, ff)
	ctx := context.Background()
	res := svc.TestInput(ctx, Input{Name: "x", Provider: ProviderLocal, Config: raw(`{}`)})
	if !res.OK {
		t.Fatalf("%+v", res)
	}
	if list, _ := svc.List(ctx); len(list) != 0 {
		t.Fatal("TestInput must not persist")
	}
}

func TestTestReportsHostKeyError(t *testing.T) {
	ff := &fakeFactory{prov: fakeProv{err: &storage.HostKeyError{Fingerprint: "SHA256:abc"}}}
	svc := newService(t, ff)
	a, _ := svc.Create(context.Background(), Input{Name: "x", Provider: ProviderSFTP, Config: raw(`{}`)})
	res, _ := svc.Test(context.Background(), a.ID)
	if res.OK || res.HostKeyFingerprint != "SHA256:abc" {
		t.Fatalf("%+v", res)
	}
}

func TestOAuthStatesSingleUseAndExpiry(t *testing.T) {
	o := NewOAuthStates()
	now := time.Now()
	o.now = func() time.Time { return now }
	st, v1 := o.New("acc-1")
	if len(st) < 32 || v1 == "" {
		t.Fatalf("state/verifier too weak: %q %q", st, v1)
	}
	if st2, v2 := o.New("acc-1"); st2 == st || v2 == v1 {
		t.Fatal("state and verifier must be random per call")
	}
	if id, v, ok := o.Consume(st); !ok || id != "acc-1" || v != v1 {
		t.Fatalf("consume: %q %q %v", id, v, ok)
	}
	if _, _, ok := o.Consume(st); ok {
		t.Fatal("state must be single use")
	}
	st3, _ := o.New("acc-2")
	o.now = func() time.Time { return now.Add(11 * time.Minute) }
	if _, _, ok := o.Consume(st3); ok {
		t.Fatal("expired state must fail")
	}
	if _, _, ok := o.Consume("unknown"); ok {
		t.Fatal("unknown state must fail")
	}
}

func TestGDriveAuthURLRequiresGDriveAccount(t *testing.T) {
	svc := newService(t, &fakeFactory{prov: fakeProv{}})
	ctx := context.Background()
	a, _ := svc.Create(ctx, Input{Name: "loc", Provider: ProviderLocal, Config: raw(`{}`)})
	if _, err := svc.GDriveAuthURL(ctx, a.ID, "http://x/cb"); !isValidation(err) {
		t.Fatalf("want validation error, got %v", err)
	}
	g, _ := svc.Create(ctx, gdrive("g", ""))
	u, err := svc.GDriveAuthURL(ctx, g.ID, "http://x/cb")
	if err != nil || !strings.Contains(u, "client_id=cid") || !strings.Contains(u, "state=") {
		t.Fatalf("url = %q err=%v", u, err)
	}
}

func TestGDriveCallbackRejectsBadState(t *testing.T) {
	svc := newService(t, &fakeFactory{prov: fakeProv{}})
	if _, err := svc.GDriveCallback(context.Background(), "nope", "code", "http://x/cb"); !errors.Is(err, ErrBadState) {
		t.Fatalf("want ErrBadState, got %v", err)
	}
}
```
Tambahkan `"io"` ke import test.

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/accounts/ -run 'Create|Update|TestTest|OAuth|GDrive' -v`
Expected: FAIL (`undefined: NewService`)

- [ ] **Step 3: Implementasi OAuth state**

`internal/accounts/oauth.go`:
```go
package accounts

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"

	"vaultory/internal/storage/gdrive"
)

const oauthStateTTL = 10 * time.Minute

type oauthState struct {
	accountID string
	verifier  string // PKCE code verifier, dikirim kembali saat Exchange
	expires   time.Time
}

// OAuthStates menyimpan state OAuth di memori: acak (crypto/rand), sekali pakai, terikat ke satu akun,
// kedaluwarsa 10 menit. Setiap state membawa PKCE verifier (gdrive.NewVerifier) yang dikembalikan Consume.
type OAuthStates struct {
	mu  sync.Mutex
	m   map[string]oauthState
	now func() time.Time
}

func NewOAuthStates() *OAuthStates { return &OAuthStates{m: map[string]oauthState{}, now: time.Now} }

// New mengembalikan state acak dan PKCE verifier yang terikat padanya.
func (o *OAuthStates) New(accountID string) (state, verifier string) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand tidak pernah gagal pada platform yang didukung
	}
	st := base64.RawURLEncoding.EncodeToString(b)
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, v := range o.m { // buang yang kedaluwarsa
		if o.now().After(v.expires) {
			delete(o.m, k)
		}
	}
	verifier = gdrive.NewVerifier()
	o.m[st] = oauthState{accountID: accountID, verifier: verifier, expires: o.now().Add(oauthStateTTL)}
	return st, verifier
}

// Consume sekali pakai: state dihapus baik valid maupun kedaluwarsa.
func (o *OAuthStates) Consume(state string) (accountID, verifier string, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	v, found := o.m[state]
	if !found {
		return "", "", false
	}
	delete(o.m, state)
	if o.now().After(v.expires) {
		return "", "", false
	}
	return v.accountID, v.verifier, true
}
```

- [ ] **Step 4: Implementasi service**

`internal/accounts/service.go`:
```go
package accounts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"vaultory/internal/storage"
	"vaultory/internal/storage/gdrive"
)

var ErrBadState = errors.New("accounts: invalid or expired oauth state")

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

func isValidation(err error) bool {
	var v *ValidationError
	return errors.As(err, &v)
}

type TestResult struct {
	OK                 bool   `json:"ok"`
	Message            string `json:"message"`
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"` // terisi bila SFTP butuh konfirmasi host key
}

type Service struct {
	store   *Store
	factory ProviderFactory
	oauth   *OAuthStates
}

func NewService(store *Store, factory ProviderFactory) *Service {
	return &Service{store: store, factory: factory, oauth: NewOAuthStates()}
}

func (s *Service) Store() *Store { return s.store }

func (s *Service) validate(ctx context.Context, in Input, secrets storage.Secrets) error {
	if !in.Provider.Valid() {
		return &ValidationError{Msg: fmt.Sprintf("unknown provider %q", in.Provider)}
	}
	if _, err := s.factory.Build(ctx, Account{Provider: in.Provider, Config: in.Config, Secrets: secrets}); err != nil {
		return &ValidationError{Msg: err.Error()}
	}
	return nil
}

func cleanName(in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	if l := len(in.Name); l < 1 || l > 64 {
		return &ValidationError{Msg: "name must be 1-64 characters"}
	}
	return nil
}

func (s *Service) List(ctx context.Context) ([]Account, error)     { return s.store.List(ctx) }
func (s *Service) Get(ctx context.Context, id string) (Account, error) { return s.store.Get(ctx, id) }

func (s *Service) Create(ctx context.Context, in Input) (Account, error) {
	if err := cleanName(&in); err != nil {
		return Account{}, err
	}
	if err := s.validate(ctx, in, in.Secrets); err != nil {
		return Account{}, err
	}
	return s.store.Create(ctx, in)
}

func (s *Service) Update(ctx context.Context, id string, in Input) (Account, error) {
	if err := cleanName(&in); err != nil {
		return Account{}, err
	}
	cur, err := s.store.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	if in.Provider != cur.Provider {
		return Account{}, &ValidationError{Msg: "provider cannot be changed"}
	}
	if err := s.validate(ctx, in, cur.Secrets.Merge(in.Secrets)); err != nil {
		return Account{}, err
	}
	return s.store.Update(ctx, id, in)
}

func (s *Service) Delete(ctx context.Context, id string) error { return s.store.Delete(ctx, id) }

func runTest(ctx context.Context, p storage.Provider) TestResult {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := p.Test(ctx)
	if err == nil {
		return TestResult{OK: true, Message: "OK"}
	}
	res := TestResult{Message: err.Error()}
	var hk *storage.HostKeyError
	if errors.As(err, &hk) {
		res.HostKeyFingerprint = hk.Fingerprint
	}
	return res
}

// Test menguji akun tersimpan dan mencatat hasilnya.
func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	a, err := s.store.Get(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	p, err := s.factory.Build(ctx, a)
	if err != nil {
		res := TestResult{Message: err.Error()}
		s.store.RecordTest(ctx, id, false, res.Message)
		return res, nil
	}
	res := runTest(ctx, p)
	if err := s.store.RecordTest(ctx, id, res.OK, res.Message); err != nil {
		return res, err
	}
	return res, nil
}

// TestInput menguji konfigurasi yang belum disimpan.
func (s *Service) TestInput(ctx context.Context, in Input) TestResult {
	p, err := s.factory.Build(ctx, Account{Provider: in.Provider, Config: in.Config, Secrets: in.Secrets})
	if err != nil {
		return TestResult{Message: err.Error()}
	}
	return runTest(ctx, p)
}

func (s *Service) gdriveAccount(ctx context.Context, id string) (Account, gdrive.Config, error) {
	a, err := s.store.Get(ctx, id)
	if err != nil {
		return Account{}, gdrive.Config{}, err
	}
	if a.Provider != ProviderGDrive {
		return Account{}, gdrive.Config{}, &ValidationError{Msg: "account is not a Google Drive account"}
	}
	var cfg gdrive.Config
	if err := strictDecode(a.Config, &cfg); err != nil {
		return Account{}, gdrive.Config{}, &ValidationError{Msg: err.Error()}
	}
	return a, cfg, nil
}

// GDriveAuthURL membuat URL persetujuan Google dengan state sekali pakai yang terikat ke akun dan
// PKCE (S256). redirectURL HARUS berasal dari konfigurasi server yang tetap (terdaftar di Google Cloud
// Console), tidak pernah dari header Host/X-Forwarded-* request.
func (s *Service) GDriveAuthURL(ctx context.Context, id, redirectURL string) (string, error) {
	a, cfg, err := s.gdriveAccount(ctx, id)
	if err != nil {
		return "", err
	}
	oc := gdrive.OAuthConfig(cfg.ClientID, a.Secrets.ClientSecret, redirectURL)
	state, verifier := s.oauth.New(id)
	return gdrive.AuthCodeURL(oc, state, gdrive.PKCEOption(verifier)), nil
}

// GDriveCallback menukar code dengan refresh token dan menyimpannya (terenkripsi) pada akun terkait.
// Mengembalikan id akun.
func (s *Service) GDriveCallback(ctx context.Context, state, code, redirectURL string) (string, error) {
	id, verifier, ok := s.oauth.Consume(state)
	if !ok {
		return "", ErrBadState
	}
	a, cfg, err := s.gdriveAccount(ctx, id)
	if err != nil {
		return "", err
	}
	oc := gdrive.OAuthConfig(cfg.ClientID, a.Secrets.ClientSecret, redirectURL)
	// gdrive.Exchange memakai http.Client SafeDialer, mengirim PKCE verifier, menolak respons tanpa
	// refresh token, dan mengembalikan error yang sudah disanitasi (tanpa client secret/token).
	refresh, err := gdrive.Exchange(ctx, oc, code, verifier)
	if err != nil {
		return "", fmt.Errorf("token exchange failed: %w", err)
	}
	_, err = s.store.Update(ctx, id, Input{Name: a.Name, Provider: a.Provider, Config: a.Config,
		Secrets: storage.Secrets{RefreshToken: refresh}})
	return id, err
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal && go test ./internal/accounts/ -v`
Expected: PASS semua

- [ ] **Step 6: Commit**

```bash
git add internal/accounts
git commit -m "feat(accounts): service with validation, connection testing and gdrive oauth"
```

---

### Task 9: API akun storage

**Files:**
- Modify: `internal/config/config.go` (+ test), `internal/api/envelope.go`, `internal/api/router.go`, `internal/app/app.go`
- Create: `internal/api/handlers_accounts.go`
- Test: `internal/api/accounts_test.go`

Pemetaan error Service -> HTTP (satu tempat: `accountHandlers.fail`):

| Error Service | HTTP | code |
|---|---|---|
| `ErrInvalid` (termasuk `ErrProviderChange`) | 422 | `validation` |
| `ErrNotFound` | 404 | `not_found` |
| `ErrNameTaken` | 409 | `name_taken` |
| `*InUseError` | 409 | `in_use` (+ `details.jobs`) |
| `ErrSecretsUnreadable` | 409 | `secrets_unreadable` |
| `ErrBadState` | 400 | `bad_state` |
| `ErrScanFailed` | 502 | `scan_failed` |
| lainnya | 500 | `internal` |

Pesan ke klien selalu lewat `accounts.UserMessage(err)` (tanpa prefix `accounts: invalid input: `, tanpa detail error tak terduga). Validasi memakai **422** secara konsisten (handler dan test); body JSON yang rusak tetap 400 `bad_request` dari `decodeJSON`.

- [ ] **Step 1: Tambah `public_url` + `OAuthRedirectURL()` pada config (test dulu)**

Redirect URI OAuth dihitung SEKALI saat startup dari konfigurasi, tidak pernah dari header `Host`/`X-Forwarded-*` request. Bila `server.public_url` kosong, defaultnya `http://<host>:<port>/api/v1/oauth/gdrive/callback` dari `server.listen` (host wildcard `0.0.0.0`/`::`/kosong menjadi `localhost`); default ini hanya cocok untuk pemakaian lokal. Di belakang reverse proxy/HTTPS, `public_url` WAJIB diisi dan URL yang sama harus didaftarkan di Google Cloud Console.

Tambahkan ke `internal/config/config_test.go`:
```go
func TestPublicURLFromYAML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("server:\n  public_url: https://backup.example.com/\n"), 0o600)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.PublicURL != "https://backup.example.com/" {
		t.Fatalf("public_url = %q", cfg.Server.PublicURL)
	}
	if got := cfg.OAuthRedirectURL(); got != "https://backup.example.com/api/v1/oauth/gdrive/callback" {
		t.Fatalf("redirect = %q", got)
	}
}

func TestOAuthRedirectURLDefaultsFromListen(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback",
		"0.0.0.0:9000":   "http://localhost:9000/api/v1/oauth/gdrive/callback",
		":9000":          "http://localhost:9000/api/v1/oauth/gdrive/callback",
		"[::1]:8080":     "http://[::1]:8080/api/v1/oauth/gdrive/callback",
	} {
		c := Default()
		c.Server.Listen = listen
		if got := c.OAuthRedirectURL(); got != want {
			t.Errorf("%s: got %q want %q", listen, got, want)
		}
	}
}

func TestPublicURLValidation(t *testing.T) {
	for _, bad := range []string{"backup.example.com", "ftp://x", "https://", "https://x/?q=1"} {
		c := Default()
		c.Server.PublicURL = bad
		if err := c.validate(); err == nil {
			t.Errorf("public_url %q must be rejected", bad)
		}
	}
}
```
Jalankan: `go test ./internal/config/ -run 'PublicURL|OAuthRedirect' -v` -> FAIL (field/method belum ada). Ubah `internal/config/config.go`: tambah import `"net/url"` dan `"strings"`, lalu
```go
type ServerConfig struct {
	Listen    string `yaml:"listen"`
	PublicURL string `yaml:"public_url"` // opsional; basis redirect URI OAuth (wajib di belakang reverse proxy)
}

const oauthCallbackPath = "/api/v1/oauth/gdrive/callback"

// OAuthRedirectURL: redirect URI Google Drive yang tetap. Dihitung dari konfigurasi saja.
func (c *Config) OAuthRedirectURL() string {
	if base := strings.TrimRight(strings.TrimSpace(c.Server.PublicURL), "/"); base != "" {
		return base + oauthCallbackPath
	}
	host, port, err := net.SplitHostPort(c.Server.Listen)
	if err != nil {
		return "" // tidak terjadi setelah validate(); Service menolak authorize bila kosong
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port) + oauthCallbackPath
}
```
dan tambahkan di `validate()` (setelah cek `Listen`):
```go
	if c.Server.PublicURL != "" {
		u, err := url.Parse(c.Server.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("server.public_url %q must be an http(s) URL without query or fragment", c.Server.PublicURL)
		}
	}
```
Jalankan ulang -> PASS.

- [ ] **Step 2: Tambah `details` pada envelope error**

Edit `internal/api/envelope.go`:
```go
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}
```
dan tambahkan fungsi:
```go
func writeErrorDetails(w http.ResponseWriter, r *http.Request, status int, code, message string, details any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(envelope{
		Error:     &apiError{Code: code, Message: message, Details: details},
		RequestID: chimw.GetReqID(r.Context()),
	})
}
```

- [ ] **Step 3: Test API (gagal dulu)**

`internal/api/accounts_test.go`:
```go
package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/secret"
)

const testRedirect = "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback"

func accountsEnvDB(t *testing.T) (*testEnv, *http.Cookie, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{2}, 32))
	svc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, time.Minute), time.Hour)
	acc := accounts.NewService(accounts.NewStore(db, box), accounts.NewFactory(), testRedirect)
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Accounts: acc, Version: "test"}))
	t.Cleanup(srv.Close)
	e := &testEnv{srv: srv}
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)
	return e, sessionCookie(r), db
}

func accountsEnv(t *testing.T) (*testEnv, *http.Cookie) {
	e, c, _ := accountsEnvDB(t)
	return e, c
}

func localBody(t *testing.T, name string) string {
	base := strings.ReplaceAll(t.TempDir(), `\`, `/`)
	return fmt.Sprintf(`{"name":%q,"provider":"local","config":{"base_path":%q},"secrets":{}}`, name, base)
}

func TestAccountsRequireAuth(t *testing.T) {
	e, _ := accountsEnv(t)
	if r := e.do(t, "GET", "/api/v1/storage-accounts", "", false); r.Code != 401 {
		t.Fatalf("code %d", r.Code)
	}
}

func TestAccountsCRUDAndTest(t *testing.T) {
	e, c := accountsEnv(t)

	r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-1"), true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %v", r.Code, r.Body)
	}
	id := r.Body["data"].(map[string]any)["id"].(string)

	if r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-1"), true, c); r.Code != 409 || errCode(r) != "name_taken" {
		t.Fatalf("duplicate name: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-2"), true, c); r.Code != 201 {
		t.Fatalf("second account: %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c)
	if list := r.Body["data"].([]any); len(list) != 2 {
		t.Fatalf("list = %d", len(list))
	}

	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c)
	if r.Body["data"].(map[string]any)["last_test_ok"] != true {
		t.Fatalf("last_test_ok not recorded: %v", r.Body)
	}

	upd := localBody(t, "renamed")
	if r := e.do(t, "PUT", "/api/v1/storage-accounts/"+id, upd, true, c); r.Code != 200 {
		t.Fatalf("update: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "DELETE", "/api/v1/storage-accounts/"+id, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c); r.Code != 404 {
		t.Fatalf("get deleted: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c); r.Code != 404 {
		t.Fatalf("test deleted: %d", r.Code)
	}
}

func TestAccountsValidationReturns422WithCleanMessage(t *testing.T) {
	e, c := accountsEnv(t)
	r := e.do(t, "POST", "/api/v1/storage-accounts", `{"name":"x","provider":"local","config":{"base_path":"relative"},"secrets":{}}`, true, c)
	if r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("code %d %v", r.Code, r.Body)
	}
	msg := r.Body["error"].(map[string]any)["message"].(string)
	if strings.Contains(msg, "accounts:") {
		t.Fatalf("internal prefix leaked: %q", msg)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts", `{"name":"  ","provider":"local","config":{},"secrets":{}}`, true, c)
	if r.Code != 422 {
		t.Fatalf("blank name: %d", r.Code)
	}
}

func TestSecretsNeverReturned(t *testing.T) {
	e, c := accountsEnv(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"TOP-SECRET-VALUE"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %v", r.Code, r.Body)
	}
	raw, _ := json.Marshal(r.Body)
	if strings.Contains(string(raw), "TOP-SECRET-VALUE") {
		t.Fatalf("secret leaked in create response: %s", raw)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c)
	raw, _ = json.Marshal(r.Body)
	if strings.Contains(string(raw), "TOP-SECRET-VALUE") || !strings.Contains(string(raw), `"client_secret":true`) {
		t.Fatalf("list response wrong: %s", raw)
	}
}

func TestAccountsTestInputOptionalAccountID(t *testing.T) {
	e, c := accountsEnv(t)
	// tanpa account_id: uji konfigurasi mentah (tidak disimpan)
	r := e.do(t, "POST", "/api/v1/storage-accounts/test", localBody(t, "unsaved"), true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test-input: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts", "", false, c); len(r.Body["data"].([]any)) != 0 {
		t.Fatal("test-input must not persist")
	}
	// account_id tak dikenal: hasil OK=false (bukan error HTTP)
	body := strings.Replace(localBody(t, "x"), "{", `{"account_id":"nope",`, 1)
	r = e.do(t, "POST", "/api/v1/storage-accounts/test", body, true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != false {
		t.Fatalf("unknown account_id: %d %v", r.Code, r.Body)
	}
}

func TestSecretsUnreadableMapsTo409AndIsRepairable(t *testing.T) {
	e, c, db := accountsEnvDB(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"OLD-SECRET"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	id := r.Body["data"].(map[string]any)["id"].(string)
	if _, err := db.Exec(`UPDATE storage_accounts SET secrets_enc='garbage' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}

	r = e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c)
	if r.Code != 409 || errCode(r) != "secrets_unreadable" {
		t.Fatalf("get: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c) // daftar tetap tampil dengan flag
	if list := r.Body["data"].([]any); len(list) != 1 || list[0].(map[string]any)["secrets_unreadable"] != true {
		t.Fatalf("list: %v", r.Body)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/gdrive/authorize", "", true, c)
	if r.Code != 409 || errCode(r) != "secrets_unreadable" {
		t.Fatalf("authorize: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != false {
		t.Fatalf("test: %d %v", r.Code, r.Body)
	}
	fix := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"NEW-SECRET"}}`
	if r := e.do(t, "PUT", "/api/v1/storage-accounts/"+id, fix, true, c); r.Code != 200 {
		t.Fatalf("repair: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c); r.Code != 200 {
		t.Fatalf("get after repair: %d %v", r.Code, r.Body)
	}
}

func TestSFTPHostKeyErrorMapping(t *testing.T) {
	e, c := accountsEnv(t)
	r := e.do(t, "POST", "/api/v1/storage-accounts/sftp-hostkey", `{"host":"","port":22}`, true, c)
	if r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("invalid: %d %v", r.Code, r.Body)
	}
	// 127.0.0.1 diblokir SafeDialer -> kegagalan scan, bukan validasi
	r = e.do(t, "POST", "/api/v1/storage-accounts/sftp-hostkey", `{"host":"127.0.0.1","port":22}`, true, c)
	if r.Code != 502 || errCode(r) != "scan_failed" {
		t.Fatalf("blocked: %d %v", r.Code, r.Body)
	}
}

func TestGDriveAuthorizeUsesConfiguredRedirect(t *testing.T) {
	e, c := accountsEnv(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"cs-value"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	id := r.Body["data"].(map[string]any)["id"].(string)
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/gdrive/authorize", "", true, c)
	if r.Code != 200 {
		t.Fatalf("authorize: %d %v", r.Code, r.Body)
	}
	u := r.Body["data"].(map[string]any)["url"].(string)
	if !strings.Contains(u, url.QueryEscape(testRedirect)) || !strings.Contains(u, "code_challenge_method=S256") {
		t.Fatalf("url = %q", u)
	}
}

func callbackLocation(t *testing.T, e *testEnv, query string) *url.URL {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(e.srv.URL + "/api/v1/oauth/gdrive/callback?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status %d", res.StatusCode)
	}
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestGDriveCallbackBadStateRedirectsWithFixedMessage(t *testing.T) {
	e, _ := accountsEnv(t)
	loc := callbackLocation(t, e, "state=bogus&code=x")
	q := loc.Query()
	if q.Get("gdrive") != "error" || q.Get("message") != "invalid or expired authorization state" {
		t.Fatalf("location %q", loc)
	}
}

func TestGDriveCallbackNeverReflectsProviderError(t *testing.T) {
	e, _ := accountsEnv(t)
	loc := callbackLocation(t, e, "error="+url.QueryEscape("<script>alert(1)</script>"))
	q := loc.Query()
	if q.Get("gdrive") != "error" || strings.Contains(q.Get("message"), "script") || q.Get("message") == "" {
		t.Fatalf("location %q", loc)
	}
}
```
Catatan: jalur sukses callback (penukaran token) diuji di `internal/accounts` lewat `Service.exchange` yang bisa disuntik; paket `api` hanya memverifikasi pemetaan error ke pesan tetap.

- [ ] **Step 4: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -run 'Accounts|Secrets|GDrive|SFTP' -v`
Expected: FAIL (`unknown field Accounts in struct literal`)

- [ ] **Step 5: Implementasi handler**

`internal/api/handlers_accounts.go`:
```go
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/accounts"
)

type accountHandlers struct {
	svc *accounts.Service
}

// fail memetakan error Service ke HTTP (lihat tabel di awal Task 9). Pesan selalu dari accounts.UserMessage.
func (h accountHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var inUse *accounts.InUseError
	msg := accounts.UserMessage(err)
	switch {
	case errors.Is(err, accounts.ErrSecretsUnreadable):
		writeError(w, r, http.StatusConflict, "secrets_unreadable", msg)
	case errors.As(err, &inUse):
		writeErrorDetails(w, r, http.StatusConflict, "in_use", msg, map[string]any{"jobs": inUse.Jobs})
	case errors.Is(err, accounts.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "name_taken", msg)
	case errors.Is(err, accounts.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", msg)
	case errors.Is(err, accounts.ErrInvalid):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", msg)
	case errors.Is(err, accounts.ErrBadState):
		writeError(w, r, http.StatusBadRequest, "bad_state", msg)
	case errors.Is(err, accounts.ErrScanFailed):
		writeError(w, r, http.StatusBadGateway, "scan_failed", msg)
	default:
		slog.ErrorContext(r.Context(), "accounts: unexpected error", "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	}
}

func (h accountHandlers) list(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.List(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]accounts.PublicAccount, 0, len(list))
	for _, a := range list {
		out = append(out, a.Public())
	}
	writeJSON(w, r, http.StatusOK, out)
}

func (h accountHandlers) get(w http.ResponseWriter, r *http.Request) {
	a, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, a.Public())
}

func (h accountHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in accounts.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	a, err := h.svc.Create(r.Context(), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, a.Public())
}

func (h accountHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in accounts.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	a, err := h.svc.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, a.Public())
}

func (h accountHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// test menguji akun tersimpan. Service.Test bisa mengembalikan hasil sekaligus error (gagal mencatat
// hasil): hasil tetap dikirim ke klien, error-nya dicatat di log.
func (h accountHandlers) test(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.Test(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if res == (accounts.TestResult{}) { // tidak ada hasil: akun tidak ada, dsb.
			h.fail(w, r, err)
			return
		}
		slog.ErrorContext(r.Context(), "accounts: record test result failed", "err", err)
	}
	writeJSON(w, r, http.StatusOK, res)
}

// testInputReq: konfigurasi belum tersimpan; account_id opsional (bila diisi, rahasia kosong
// memakai rahasia tersimpan akun itu, mis. saat mengedit akun).
type testInputReq struct {
	AccountID string `json:"account_id"`
	accounts.Input
}

func (h accountHandlers) testInput(w http.ResponseWriter, r *http.Request) {
	var in testInputReq
	if !decodeJSON(w, r, &in) {
		return
	}
	writeJSON(w, r, http.StatusOK, h.svc.TestInput(r.Context(), in.AccountID, in.Input))
}

type hostKeyReq struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

func (h accountHandlers) sftpHostKey(w http.ResponseWriter, r *http.Request) {
	var in hostKeyReq
	if !decodeJSON(w, r, &in) {
		return
	}
	fp, err := h.svc.ScanSFTPHostKey(r.Context(), in.Host, in.Port) // ErrInvalid->422, ErrScanFailed->502
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"fingerprint": fp})
}

// gdriveAuthorize: redirect URI tetap dari konfigurasi (Service dibuat dengan config.OAuthRedirectURL()).
func (h accountHandlers) gdriveAuthorize(w http.ResponseWriter, r *http.Request) {
	u, err := h.svc.GDriveAuthURL(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"url": u})
}

// callbackMessage memetakan error ke pesan TETAP per kelas error; err.Error() dan parameter `error`
// dari Google tidak pernah diteruskan ke URL redirect.
func callbackMessage(err error) string {
	switch {
	case errors.Is(err, accounts.ErrBadState):
		return "invalid or expired authorization state"
	case errors.Is(err, accounts.ErrNotFound):
		return "storage account no longer exists"
	case errors.Is(err, accounts.ErrSecretsUnreadable):
		return "stored credentials cannot be decrypted; re-enter them"
	case errors.Is(err, accounts.ErrInvalid):
		return "invalid authorization request"
	case errors.Is(err, accounts.ErrExchangeFailed):
		return "google token exchange failed"
	default:
		return "authorization failed"
	}
}

// gdriveCallback dipanggil oleh redirect Google (navigasi lintas-situs, cookie sesi SameSite=Strict tidak ikut),
// sehingga keamanannya bertumpu pada state acak sekali-pakai.
func (h accountHandlers) gdriveCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back := func(ok bool, msg string) {
		v := url.Values{}
		if ok {
			v.Set("gdrive", "ok")
		} else {
			v.Set("gdrive", "error")
			v.Set("message", msg)
		}
		http.Redirect(w, r, "/?"+v.Encode()+"#/storage-accounts", http.StatusFound)
	}
	if q.Get("error") != "" { // user menolak / Google menolak; teks dari query tidak dipantulkan
		back(false, "authorization was denied or failed")
		return
	}
	if _, err := h.svc.GDriveCallback(context.WithoutCancel(r.Context()), q.Get("state"), q.Get("code")); err != nil {
		if callbackMessage(err) == "authorization failed" {
			slog.ErrorContext(r.Context(), "gdrive callback failed", "err", err)
		}
		back(false, callbackMessage(err))
		return
	}
	back(true, "")
}
```

- [ ] **Step 6: Daftarkan rute dan dependensi**

Edit `internal/api/router.go`: tambah field `Accounts *accounts.Service` pada `Deps` (tanpa `PublicURL`; redirect URI sudah ada di dalam Service), import `"vaultory/internal/accounts"`, lalu ganti grup terautentikasi kosong dengan:
```go
		if d.Accounts != nil {
			ah := accountHandlers{svc: d.Accounts}
			// callback OAuth publik (dilindungi state sekali-pakai, bukan sesi)
			r.Get("/oauth/gdrive/callback", ah.gdriveCallback)

			r.Group(func(r chi.Router) {
				r.Use(requireAuth(d.Auth))
				r.Route("/storage-accounts", func(r chi.Router) {
					r.Get("/", ah.list)
					r.Post("/", ah.create)
					r.Post("/test", ah.testInput)
					r.Post("/sftp-hostkey", ah.sftpHostKey)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", ah.get)
						r.Put("/", ah.update)
						r.Delete("/", ah.delete)
						r.Post("/test", ah.test)
						r.Post("/gdrive/authorize", ah.gdriveAuthorize)
					})
				})
			})
		}
```
(Pertahankan blok `r.Group(...)` terautentikasi kosong "Rute terautentikasi lain" yang sudah ada bila masih diperlukan plan berikutnya.)

Edit `internal/app/app.go`: buat box dan service dengan redirect URI yang dihitung sekali dari config, lalu teruskan ke router:
```go
	box, err := secret.NewBox(key)
	if err != nil { // gagal cepat bila key tidak valid
		return err
	}
	redirectURL := cfg.OAuthRedirectURL()
	accountSvc := accounts.NewService(accounts.NewStore(db, box), accounts.NewFactory(), redirectURL)
	log.Info("google drive oauth redirect uri (register this in Google Cloud Console)", "uri", redirectURL)
```
(ganti pengecekan `if _, err := secret.NewBox(key)` sebelumnya), tambah import `"vaultory/internal/accounts"`, dan ubah pembuatan router:
```go
		Handler: api.NewRouter(api.Deps{Auth: authSvc, Accounts: accountSvc, Version: version}),
```

- [ ] **Step 7: Jalankan seluruh test**

Run: `gofmt -w internal && go vet ./... && go test ./... -race -count=1`
Expected: PASS semua. Status create adalah 201; validasi 422.

- [ ] **Step 8: Smoke test manual dua akun sejenis**

```bash
export VAULTORY_DATA_DIR="$(mktemp -d)"; go run ./cmd/vaultory & sleep 2
H='-H Content-Type:application/json -H X-Vaultory-CSRF:1'
curl -s -c /tmp/vj $H -X POST localhost:8080/api/v1/auth/setup -d '{"username":"admin","password":"a-long-password"}' >/dev/null
for n in a b; do D=$(mktemp -d); curl -s -b /tmp/vj $H -X POST localhost:8080/api/v1/storage-accounts -d "{\"name\":\"local-$n\",\"provider\":\"local\",\"config\":{\"base_path\":\"$D\"},\"secrets\":{}}"; echo; done
curl -s -b /tmp/vj localhost:8080/api/v1/storage-accounts; kill %1
```
Expected: dua akun `local-a` dan `local-b` terbuat; daftar memuat keduanya tanpa field rahasia.

- [ ] **Step 9: Commit**

```bash
git add internal
git commit -m "feat(api): storage account endpoints with multi-account support, sftp host key scan, gdrive oauth"
```

---

## Self-Review (Plan 3)

- **Spec coverage:** §8.1 interface (+`Stat`); §8.2 banyak akun per provider (store, uji multi-akun, token terpisah, hapus diblokir bila dipakai); §8.3 konfigurasi dan rahasia per provider (Task 1, 4–7), SFTP host key wajib + pemindai + konfirmasi lewat `HostKeyError`, GDrive OAuth per akun dengan scope minimum, Local tulis `.partial` + rename + anti-traversal, FTP/SFTP unggah `.partial` + rename, S3/R2 multipart via `manager`; §11 SSRF (`SafeDialer`), rahasia terenkripsi dan tidak pernah dikembalikan (test eksplisit); §12 endpoint `/storage-accounts*`, `/oauth/gdrive/callback`. Verifikasi pasca-upload tersedia lewat `Stat`/ukuran (dipakai worker di Plan 4b).
- **Placeholder scan:** tidak ada TBD. Satu catatan eksplisit: variabel `ssh` di `sftp.connect` ditandai untuk di-rename bila linter mengeluh. Library FTP punya kriteria penerimaan dan jalur fallback yang terbatas pada satu file.
- **Konsistensi tipe:** `storage.Provider/Object/Secrets/HostKeyError/ErrNotFound`, `accounts.Account/Input/PublicAccount/Provider*`, `accounts.ProviderFactory` (dipakai Plan 4b), `accounts.NewService(store, factory, redirectURL)` dan `accounts.Service` (`List/Get/Create/Update/Delete/Test/TestInput(ctx, id, in)/ScanSFTPHostKey/GDriveAuthURL(ctx, id)/GDriveCallback(ctx, state, code)`), `accounts.UserMessage`, `accounts.InUseError` dan sentinel `ErrInvalid/ErrNotFound/ErrNameTaken/ErrBadState/ErrSecretsUnreadable/ErrExchangeFailed/ErrScanFailed` konsisten antar task. `New(cfg, storage.Secrets)` seragam di semua provider.
- **Risiko untuk diverifikasi saat eksekusi:** (1) API `goftp` dan nama field `RequestChecksumCalculation` pada SDK AWS bergantung versi; kompilasi akan menunjukkan penyesuaian kecil. (2) Test SFTP in-process dilewati di Windows. (3) Google Drive hanya bisa diuji manual (butuh kredensial); logika murni (escape, split key, URL otorisasi, validasi) diuji unit.
