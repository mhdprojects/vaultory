package gdrive

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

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
	if q.Get("redirect_uri") != "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback" {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
}

func TestAuthCodeURLPKCE(t *testing.T) {
	cfg := OAuthConfig("cid", "cs", "http://127.0.0.1/cb")
	v := NewVerifier()
	if len(v) < 43 {
		t.Fatalf("verifier too short: %d", len(v))
	}
	if v == NewVerifier() {
		t.Fatal("verifier must be random")
	}
	u, _ := url.Parse(AuthCodeURL(cfg, "s", PKCEOption(v)))
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("code_challenge") == v {
		t.Fatalf("pkce params wrong: %v", q)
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
	for _, k := range []string{"a/x.partial", "a/x.old", "a/.vaultory-probe-1"} {
		if _, _, err := splitKey(k); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("%q must be rejected as reserved, got %v", k, err)
		}
	}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func rootID(t *testing.T, f *fakeDrive) string {
	r := f.byName("root", "Vaultory")
	if len(r) != 1 {
		t.Fatalf("expected exactly one root folder, got %d", len(r))
	}
	return r[0].id
}

func TestUploadStatListDelete(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	// Dibuat lewat nama sementara .partial lalu di-rename; tidak ada sisa.
	var sawPartial bool
	for _, n := range f.createdNames {
		if strings.HasSuffix(n, ".partial") {
			sawPartial = true
		}
	}
	if !sawPartial {
		t.Error("upload must go through a .partial temp name")
	}
	for _, n := range f.names() {
		if strings.HasSuffix(n, ".partial") || strings.HasSuffix(n, ".old") {
			t.Errorf("leftover %q", n)
		}
	}
	o, err := p.Stat(ctx, "db-a/job/x.zip")
	if err != nil || o.Size != 5 || o.Key != "db-a/job/x.zip" || o.ModTime.IsZero() {
		t.Fatalf("stat = %+v, %v", o, err)
	}
	if _, err := p.Stat(ctx, "db-a/job/missing.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := p.Stat(ctx, "nodir/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("want ErrNotFound for missing dir, got %v", err)
	}
	objs, err := p.List(ctx, "")
	if err != nil || len(objs) != 1 || objs[0].Key != "db-a/job/x.zip" || objs[0].Size != 5 {
		t.Fatalf("list = %+v, %v", objs, err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if err := p.Delete(ctx, "never/existed.zip"); err != nil {
		t.Fatalf("delete of missing dir must be idempotent: %v", err)
	}
	if _, err := p.Stat(ctx, "db-a/job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("want ErrNotFound after delete, got %v", err)
	}
}

func TestEmptyProviderListAndStat(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	objs, err := p.List(ctx, "")
	if err != nil || len(objs) != 0 {
		t.Fatalf("list = %v, %v", objs, err)
	}
	if _, err := p.Stat(ctx, "a.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if len(f.names()) != 0 {
		t.Errorf("read-only operations must not create folders: %v", f.names())
	}
}

func TestUploadReplacesWithoutDuplicates(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	for _, body := range []string{"one", "twotwo", "333"} {
		if err := p.Upload(ctx, "a.zip", strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	got := f.byName(rootID(t, f), "a.zip")
	if len(got) != 1 || string(got[0].data) != "333" {
		t.Fatalf("want exactly one a.zip with last content, got %d", len(got))
	}
	for _, n := range f.names() {
		if n != "Vaultory" && n != "a.zip" {
			t.Errorf("leftover %q", n)
		}
	}
}

func TestPreexistingDuplicatesCollapsedAndDeleted(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	root := rootID(t, f)
	f.mu.Lock()
	f.add("dup.zip", root, "application/octet-stream", []byte("old"))
	f.add("dup.zip", root, "application/octet-stream", []byte("older2"))
	f.mu.Unlock()
	objs, err := p.List(ctx, "")
	if err != nil || len(objs) != 1 {
		t.Fatalf("list must dedupe by key: %+v %v", objs, err)
	}
	if err := p.Upload(ctx, "dup.zip", strings.NewReader("new"), 3); err != nil {
		t.Fatal(err)
	}
	got := f.byName(root, "dup.zip")
	if len(got) != 1 || string(got[0].data) != "new" {
		t.Fatalf("duplicates must collapse on upload, got %d", len(got))
	}
	f.mu.Lock()
	f.add("dup.zip", root, "application/octet-stream", []byte("again"))
	f.mu.Unlock()
	if err := p.Delete(ctx, "dup.zip"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.byName(root, "dup.zip")); n != 0 {
		t.Fatalf("delete must remove all duplicates, %d left", n)
	}
}

func TestUploadSizeMismatchCleansUp(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "a.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	f.sizeDelta = 7 // server melaporkan ukuran salah
	err := p.Upload(ctx, "a.zip", strings.NewReader("brandnew"), 8)
	if err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("want size error, got %v", err)
	}
	f.sizeDelta = 0
	for _, n := range f.names() {
		if strings.HasSuffix(n, ".partial") {
			t.Errorf("partial %q not cleaned", n)
		}
	}
	got := f.byName(rootID(t, f), "a.zip")
	if len(got) != 1 || string(got[0].data) != "hello" {
		t.Fatal("old object must survive a failed upload")
	}
}

func TestUploadRenameFailureRestoresAndCleans(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "a.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	f.failPatch, f.failPatchName = true, "a.zip" // rename partial -> final gagal
	err := p.Upload(ctx, "a.zip", strings.NewReader("brandnew"), 8)
	if err == nil {
		t.Fatal("expected error")
	}
	f.failPatch = false
	root := rootID(t, f)
	got := f.byName(root, "a.zip")
	if len(got) != 1 || string(got[0].data) != "hello" {
		t.Fatalf("old object must be restored, got %d files", len(got))
	}
	for _, n := range f.names() {
		if n != "Vaultory" && n != "a.zip" {
			t.Errorf("leftover %q", n)
		}
	}
}

func TestUploadResumableLarge(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	data := make([]byte, 700<<10)
	_, _ = rand.Read(data)
	// Reader tanpa Len/Seek memaksa jalur resumable per chunk.
	if err := p.Upload(ctx, "big/b.bin", io.MultiReader(bytes.NewReader(data)), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if f.chunks < 3 {
		t.Errorf("expected chunked upload, chunks=%d", f.chunks)
	}
	o, err := p.Stat(ctx, "big/b.bin")
	if err != nil || o.Size != int64(len(data)) {
		t.Fatalf("stat = %+v %v", o, err)
	}
}

func TestUploadCancelLeavesNothing(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx, cancel := context.WithCancel(ctxT(t))
	f.onChunk = func(n int) {
		if n == 1 {
			cancel()
		}
	}
	data := make([]byte, 900<<10)
	err := p.Upload(ctx, "big.bin", io.MultiReader(bytes.NewReader(data)), int64(len(data)))
	if err == nil {
		t.Fatal("expected cancel error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.files {
		if x.mime != folderMime {
			t.Errorf("file %q left behind after cancel", x.name)
		}
	}
}

func TestQueryInjection(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	evil := `x' or '1'='1.zip`
	if err := p.Upload(ctx, evil, strings.NewReader("e"), 1); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "other.zip", strings.NewReader("o"), 1); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, `d' in parents or 'a/f.zip`, strings.NewReader("z"), 1); err != nil {
		t.Fatal(err)
	}
	o, err := p.Stat(ctx, evil)
	if err != nil || o.Size != 1 {
		t.Fatalf("stat evil = %+v %v", o, err)
	}
	if _, err := p.Stat(ctx, "x"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("injection leaked a match: %v", err)
	}
	if _, err := p.Stat(ctx, `x' or name != 'zz`); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("injection leaked a match: %v", err)
	}
	objs, err := p.List(ctx, "")
	if err != nil || len(objs) != 3 {
		t.Fatalf("list = %+v %v", objs, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var sawEscaped bool
	for _, q := range f.qs {
		if strings.Contains(q, `x\' or \'1\'=\'1.zip`) {
			sawEscaped = true
		}
	}
	if !sawEscaped {
		t.Error("quotes in names must be escaped in q")
	}
}

func TestContainmentOnlyUnderRootFolder(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.add("secret.zip", "root", "application/octet-stream", []byte("outside"))
	f.add("secret.zip", "some-other-folder", "application/octet-stream", []byte("outside"))
	f.mu.Unlock()
	if _, err := p.Stat(ctx, "secret.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("file outside the root folder must be invisible: %v", err)
	}
	if err := p.Delete(ctx, "secret.zip"); err != nil {
		t.Fatal(err)
	}
	if len(f.byName("root", "secret.zip")) != 1 || len(f.byName("some-other-folder", "secret.zip")) != 1 {
		t.Fatal("delete must not touch files outside the root folder")
	}
	objs, _ := p.List(ctx, "")
	if len(objs) != 0 {
		t.Fatalf("list leaked outside files: %+v", objs)
	}
	// Key tidak pernah dipakai sebagai ID file: key berisi "id1" hanyalah nama.
	if err := p.Delete(ctx, "id1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.files["id1"]; !ok {
		t.Fatal("a key must never be interpreted as a Drive file ID")
	}
}

func TestListPaginationAndPrefix(t *testing.T) {
	f := newFakeDrive(t)
	f.pageCap = 2
	p := f.provider(t)
	ctx := ctxT(t)
	keys := []string{"a/1.zip", "a/2.zip", "a/3.zip", "a/sub/4.zip", "b/5.zip", "6.zip"}
	for _, k := range keys {
		if err := p.Upload(ctx, k, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
	objs, err := p.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range objs {
		got = append(got, o.Key)
	}
	want := "6.zip a/1.zip a/2.zip a/3.zip a/sub/4.zip b/5.zip"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
	objs, err = p.List(ctx, "a/")
	if err != nil || len(objs) != 4 || objs[0].Key != "a/1.zip" {
		t.Fatalf("prefix list = %+v %v", objs, err)
	}
	objs, err = p.List(ctx, "zzz")
	if err != nil || len(objs) != 0 {
		t.Fatalf("missing prefix list = %+v %v", objs, err)
	}
}

func TestListHidesReservedNames(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	root := rootID(t, f)
	f.mu.Lock()
	f.add("a.zip.deadbeef.partial", root, "application/octet-stream", nil)
	f.add("a.zip.deadbeef.old", root, "application/octet-stream", nil)
	f.add("b.zip", root, "application/octet-stream", []byte("b"))
	f.mu.Unlock()
	objs, _ := p.List(ctx, "")
	if len(objs) != 1 || objs[0].Key != "b.zip" {
		t.Fatalf("got %+v", objs)
	}
}

func TestTokenRefreshUsesConfiguredSecretsAndCaches(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	for i := 0; i < 3; i++ {
		if err := p.Test(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokenHit != 1 {
		t.Errorf("token endpoint hit %d times, want 1 (cached)", f.tokenHit)
	}
	tk := f.tokens[0]
	if tk.Get("grant_type") != "refresh_token" || tk.Get("refresh_token") != "REFRESH-SECRET" || tk.Get("client_id") != "cid" {
		t.Fatalf("token request = %v", tk)
	}
}

func TestErrorsNeverLeakSecrets(t *testing.T) {
	f := newFakeDrive(t)
	f.refreshOK = "something-else" // refresh token dari akun ditolak
	p := f.provider(t)
	err := p.Test(ctxT(t))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{"REFRESH-SECRET", "CLIENT-SECRET"} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error leaks %s: %v", s, err)
		}
	}
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("error should keep the OAuth error code: %v", err)
	}
	// bad client secret path
	p2, _ := New(Config{ClientID: "cid"}, storage.Secrets{ClientSecret: "wrong", RefreshToken: "REFRESH-SECRET"})
	p2.apiEndpoint, p2.tokenURL = f.api.URL+"/drive/v3/", f.tok.URL+"/token"
	err = p2.Test(ctxT(t))
	if err == nil || strings.Contains(err.Error(), "REFRESH-SECRET") || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("got %v", err)
	}
}

func TestHTTPClientIsHardened(t *testing.T) {
	c := newHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Error("proxy must be nil (SafeDialer only guards direct dials)")
	}
	if tr.DialContext == nil {
		t.Error("DialContext must be SafeDialer")
	}
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("TLS verification must stay on")
	}
}

func TestTokenEndpointGoesThroughSafeDialer(t *testing.T) {
	p, _ := New(Config{ClientID: "cid"}, storage.Secrets{ClientSecret: "cs", RefreshToken: "rt"})
	p.tokenURL = "http://169.254.169.254/token"
	err := p.Test(ctxT(t))
	if err == nil || !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("token refresh must be blocked by SafeDialer, got %v", err)
	}
}

func TestDriveEndpointGoesThroughSafeDialer(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	p.apiEndpoint = "http://169.254.169.254/"
	err := p.Test(ctxT(t))
	if err == nil || !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("drive calls must be blocked by SafeDialer, got %v", err)
	}
}

func TestExchangeWithPKCE(t *testing.T) {
	f := newFakeDrive(t)
	cfg := OAuthConfig("cid", "CLIENT-SECRET", "http://127.0.0.1:8080/cb")
	cfg.Endpoint.TokenURL = f.tok.URL + "/token"
	v := NewVerifier()
	rt, err := Exchange(ctxT(t), cfg, "good-code", v)
	if err != nil || rt != "NEW-REFRESH" {
		t.Fatalf("exchange = %q %v", rt, err)
	}
	tk := f.tokens[0]
	if tk.Get("code_verifier") != v || tk.Get("redirect_uri") != "http://127.0.0.1:8080/cb" || tk.Get("grant_type") != "authorization_code" {
		t.Fatalf("exchange request = %v", tk)
	}
	if _, err := Exchange(ctxT(t), cfg, "bad-code", v); err == nil {
		t.Fatal("bad code must fail")
	} else if strings.Contains(err.Error(), "CLIENT-SECRET") {
		t.Fatalf("leak: %v", err)
	}
	// Tanpa refresh token dalam respons -> error jelas.
	if _, err := Exchange(ctxT(t), cfg, "good-code", ""); err == nil {
		t.Fatal("missing refresh token must fail")
	}
	blocked := OAuthConfig("cid", "cs", "http://127.0.0.1/cb")
	blocked.Endpoint.TokenURL = "http://169.254.169.254/token"
	if _, err := Exchange(ctxT(t), blocked, "c", v); !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("exchange must use the safe client, got %v", err)
	}
}

func TestCtxPropagation(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Test(ctx); err == nil {
		t.Fatal("cancelled ctx must fail Test")
	}
	if _, err := p.List(ctx, ""); err == nil {
		t.Fatal("cancelled ctx must fail List")
	}
	_ = fmt.Sprint()
}

func TestConcurrentUploadsCreateOneFolder(t *testing.T) {
	f := newFakeDrive(t)
	f.listDelay = 15 * time.Millisecond
	p := f.provider(t)
	ctx := ctxT(t)
	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			errs <- p.Upload(ctx, fmt.Sprintf("newdir/sub/f%d.zip", i), strings.NewReader("data"), 4)
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	root := rootID(t, f)
	nd := f.byName(root, "newdir")
	if len(nd) != 1 {
		t.Fatalf("want exactly one newdir folder, got %d", len(nd))
	}
	sub := f.byName(nd[0].id, "sub")
	if len(sub) != 1 {
		t.Fatalf("want exactly one sub folder, got %d", len(sub))
	}
	objs, err := p.List(ctx, "newdir/")
	if err != nil || len(objs) != n {
		t.Fatalf("want %d files, got %d (%v)", n, len(objs), err)
	}
}

// Dua proses (atau provider) bisa membuat folder ganda; yang terbuat belakangan harus dibuang
// dan folder tertua yang dipakai.
func TestEnsureFolderResolvesToOldestAfterCreate(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	root := rootID(t, f)
	// Simulasikan pesaing: folder "d" dibuat tepat setelah pencarian kosong kita.
	f.afterEmptyList = func() {
		f.afterEmptyList = nil
		f.add("d", root, folderMime, nil)
	}
	if err := p.Upload(ctx, "d/x.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	ds := f.byName(root, "d")
	if len(ds) != 1 {
		t.Fatalf("duplicate folder must be removed, got %d", len(ds))
	}
	if got := f.byName(ds[0].id, "x.zip"); len(got) != 1 {
		t.Fatalf("file must live in the oldest folder, got %d", len(got))
	}
}

func TestRootDeletedIsRecreated(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "a.zip", strings.NewReader("1"), 1); err != nil {
		t.Fatal(err)
	}
	old := rootID(t, f)
	f.mu.Lock()
	delete(f.files, old)
	f.mu.Unlock()
	if err := p.Upload(ctx, "b.zip", strings.NewReader("22"), 2); err != nil {
		t.Fatalf("upload after root deletion: %v", err)
	}
	if rootID(t, f) == old {
		t.Fatal("root must be recreated")
	}
	if _, err := p.Stat(ctx, "b.zip"); err != nil {
		t.Fatal(err)
	}
}

func TestRootTrashedIsNotUsed(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "a.zip", strings.NewReader("1"), 1); err != nil {
		t.Fatal(err)
	}
	old := rootID(t, f)
	f.mu.Lock()
	f.files[old].trashed = true
	f.mu.Unlock()
	if err := p.Test(ctx); err != nil {
		t.Fatalf("Test must recover from trashed root: %v", err)
	}
	if err := p.Upload(ctx, "b.zip", strings.NewReader("22"), 2); err != nil {
		t.Fatal(err)
	}
	if got := f.byName(old, "b.zip"); len(got) != 0 {
		t.Fatal("must never write into a trashed root")
	}
	if _, err := p.Stat(ctx, "b.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "a.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("old content lives in the trashed folder, got %v", err)
	}
}

func TestRootTrashedReadOnlyIsNotFound(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "a.zip", strings.NewReader("1"), 1); err != nil {
		t.Fatal(err)
	}
	rid := rootID(t, f)
	f.mu.Lock()
	f.files[rid].trashed = true
	f.mu.Unlock()
	if _, err := p.Stat(ctx, "a.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if objs, err := p.List(ctx, ""); err != nil || len(objs) != 0 {
		t.Fatalf("list = %v, %v", objs, err)
	}
}

func TestFolderNameValidation(t *testing.T) {
	sec := storage.Secrets{ClientSecret: "cs"}
	for _, n := range []string{".", "..", "a\x00b", "a\nb", "a\x7fb", strings.Repeat("x", 256)} {
		if _, err := New(Config{ClientID: "cid", FolderName: n}, sec); err == nil {
			t.Errorf("folder_name %q must be rejected", n)
		}
	}
	for _, n := range []string{"Vaultory", "My Backups", "..x", strings.Repeat("x", 255)} {
		if _, err := New(Config{ClientID: "cid", FolderName: n}, sec); err != nil {
			t.Errorf("folder_name %q must be accepted: %v", n, err)
		}
	}
}

func TestUploadEmptyFile(t *testing.T) {
	f := newFakeDrive(t)
	p := f.provider(t)
	ctx := ctxT(t)
	if err := p.Upload(ctx, "dir/empty.bin", strings.NewReader(""), 0); err != nil {
		t.Fatal(err)
	}
	o, err := p.Stat(ctx, "dir/empty.bin")
	if err != nil || o.Size != 0 {
		t.Fatalf("stat = %+v, %v", o, err)
	}
	objs, err := p.List(ctx, "")
	if err != nil || len(objs) != 1 || objs[0].Key != "dir/empty.bin" {
		t.Fatalf("list = %+v, %v", objs, err)
	}
}
