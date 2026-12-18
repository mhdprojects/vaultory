package ftp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"vaultory/internal/storage"
)

func secretsPW(pw string) storage.Secrets { return storage.Secrets{Password: pw} }

func roundTrip(t *testing.T, mode string, noMLST bool) {
	s := newFake(t, mode)
	s.noMLST = noMLST
	p := s.provider(t, mode)
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatalf("Test: %v", err)
	}
	if err := p.Upload(ctx, "job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if b, _ := s.file("/backups/job/x.zip"); string(b) != "hello" {
		t.Fatalf("stored %q (files %v)", b, s.names())
	}
	// timpa objek yang sudah ada
	if err := p.Upload(ctx, "job/x.zip", strings.NewReader("hello2"), -1); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	obj, err := p.Stat(ctx, "job/x.zip")
	if err != nil || obj.Size != 6 || obj.Key != "job/x.zip" {
		t.Fatalf("stat %+v %v", obj, err)
	}
	if _, err := p.Stat(ctx, "job/none.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("stat missing: %v", err)
	}
	if _, err := p.Stat(ctx, "job"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("stat dir must be not found: %v", err)
	}
	list, err := p.List(ctx, "")
	if err != nil || len(list) != 1 || list[0].Key != "job/x.zip" || list[0].Size != 6 {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "job/x.zip"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if _, err := p.Stat(ctx, "job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if n := s.names(); len(n) != 0 {
		t.Fatalf("leftover files: %v", n)
	}
	s.waitClosed(t)
}

func TestRoundTripPlain(t *testing.T)          { roundTrip(t, "none", false) }
func TestRoundTripPlainNoMLST(t *testing.T)    { roundTrip(t, "none", true) }
func TestRoundTripExplicitTLS(t *testing.T)    { roundTrip(t, "explicit", false) }
func TestRoundTripImplicitTLS(t *testing.T)    { roundTrip(t, "implicit", false) }
func TestRoundTripImplicitNoMLST(t *testing.T) { roundTrip(t, "implicit", true) }

func TestTLSVerifiedByDefaultAndOptInSkip(t *testing.T) {
	for _, mode := range []string{"explicit", "implicit"} {
		s := newFake(t, mode)
		p := s.provider(t, mode)
		p.rootCAs = nil // sertifikat self-signed tidak dipercaya
		err := p.Test(context.Background())
		if err == nil {
			t.Fatalf("%s: untrusted certificate must be rejected by default", mode)
		}
		if s.logged("USER") {
			t.Fatalf("%s: credentials must not be sent before TLS verification", mode)
		}
		skip := s.provider(t, mode, func(c *Config) { c.TLSInsecureSkipVerify = true })
		skip.rootCAs = nil
		if err := skip.Test(context.Background()); err != nil {
			t.Fatalf("%s: explicit skip-verify opt-in must connect: %v", mode, err)
		}
	}
}

func TestExplicitTLSRequiredWhenServerLacksIt(t *testing.T) {
	s := newFake(t, "none") // server tanpa TLS
	p := s.provider(t, "explicit")
	if err := p.Test(context.Background()); err == nil {
		t.Fatal("explicit mode must fail (never downgrade) when AUTH TLS is refused")
	}
	if s.logged("USER") {
		t.Fatal("credentials must not be sent when TLS cannot be established")
	}
}

func TestPasvIPIgnoredAndDataGoesToControlHost(t *testing.T) {
	s := newFake(t, "none")
	s.noEPSV = true
	s.pasvIP = "127,0,0,2" // IP lain yang diumumkan server (nothing listens there); harus diabaikan
	p := s.provider(t, "none")
	ctx := context.Background()
	if err := p.Upload(ctx, "a.zip", strings.NewReader("data"), 4); err != nil {
		t.Fatalf("upload must succeed using control IP, ignoring PASV IP: %v", err)
	}
	if !s.logged("PASV") {
		t.Fatal("PASV path was not exercised")
	}
	if s.pasv.Load() == 0 {
		t.Fatal("no data connection reached the control host")
	}
}

func TestBlockedControlAddressRejected(t *testing.T) {
	p, err := New(Config{Host: "169.254.169.254", Port: 21, Username: "u", RemoteDir: "/b", TLSMode: "none"}, secretsPW("pw"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Test(context.Background()); !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress, got %v", err)
	}
}

func TestLoginFailureDoesNotLeakPassword(t *testing.T) {
	s := newFake(t, "none")
	p, _ := New(Config{Host: "127.0.0.1", Port: s.port(), Username: "bob", RemoteDir: "/b", TLSMode: "none"}, secretsPW("wrong-s3cret"))
	err := p.Test(context.Background())
	if err == nil {
		t.Fatal("expected login failure")
	}
	if strings.Contains(err.Error(), "wrong-s3cret") {
		t.Fatalf("error leaks password: %v", err)
	}
	s.waitClosed(t)
}

func TestSizeMismatchCleansTemp(t *testing.T) {
	s := newFake(t, "none")
	s.truncateStor = true
	p := s.provider(t, "none")
	err := p.Upload(context.Background(), "a/x.zip", strings.NewReader("hello"), -1)
	if err == nil || !strings.Contains(err.Error(), "remote size") {
		t.Fatalf("expected remote size mismatch, got %v", err)
	}
	if n := s.names(); len(n) != 0 {
		t.Fatalf("temp not cleaned: %v", n)
	}
	// ukuran deklarasi tidak cocok dengan data
	s.truncateStor = false
	if err := p.Upload(context.Background(), "a/y.zip", strings.NewReader("hello"), 9); err == nil {
		t.Fatal("declared size mismatch must fail")
	}
	if n := s.names(); len(n) != 0 {
		t.Fatalf("temp not cleaned: %v", n)
	}
}

func TestUploadFailsWhenSizeCannotBeVerified(t *testing.T) {
	s := newFake(t, "none")
	s.noSize = true
	p := s.provider(t, "none")
	if err := p.Upload(context.Background(), "x.zip", strings.NewReader("hello"), 5); err == nil {
		t.Fatal("upload must fail closed when SIZE is unavailable")
	}
	if n := s.names(); len(n) != 0 {
		t.Fatalf("temp not cleaned: %v", n)
	}
}

func TestReplaceAsideWhenServerRefusesOverwrite(t *testing.T) {
	s := newFake(t, "none")
	s.noOverwrite = true
	p := s.provider(t, "none")
	ctx := context.Background()
	if err := p.Upload(ctx, "x.zip", strings.NewReader("old"), 3); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "x.zip", strings.NewReader("newer"), 5); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if b, _ := s.file("/backups/x.zip"); string(b) != "newer" {
		t.Fatalf("content %q", b)
	}
	if n := s.names(); len(n) != 1 {
		t.Fatalf("leftovers: %v", n)
	}
}

// fakeReplace memodelkan server yang menolak rename ke nama ada dan gagal pada rename tmp->full
// setelah target dipindah.
type fakeReplace struct {
	files    map[string]string
	failTo   string
	failFrom string
	renames  int
}

var errBoom = errors.New("boom")

func (f *fakeReplace) Rename(from, to string) error {
	f.renames++
	if _, exists := f.files[to]; exists {
		return errBoom // tidak boleh menimpa
	}
	if from == f.failFrom && to == f.failTo {
		return errBoom
	}
	f.files[to] = f.files[from]
	delete(f.files, from)
	return nil
}
func (f *fakeReplace) FileSize(p string) (int64, error) {
	if v, ok := f.files[p]; ok {
		return int64(len(v)), nil
	}
	return 0, errBoom
}
func (f *fakeReplace) Delete(p string) error { delete(f.files, p); return nil }

func TestReplaceRestoresOldWhenSecondRenameFails(t *testing.T) {
	f := &fakeReplace{files: map[string]string{"/f": "old", "/tmp": "new"}, failTo: "/f", failFrom: "/tmp"}
	if err := replace(f, "/tmp", "/f"); err == nil {
		t.Fatal("expected error")
	}
	if f.files["/f"] != "old" {
		t.Fatalf("old object lost: %v", f.files)
	}
	if f.files["/tmp"] != "new" || len(f.files) != 2 {
		t.Fatalf("unexpected state: %v", f.files)
	}
}

func TestReplaceNoTargetReturnsOriginalError(t *testing.T) {
	f := &fakeReplace{files: map[string]string{"/tmp": "new"}, failTo: "/f", failFrom: "/tmp"}
	if err := replace(f, "/tmp", "/f"); !errors.Is(err, errBoom) {
		t.Fatalf("got %v", err)
	}
	if f.renames != 1 {
		t.Fatalf("must not attempt aside-rename when target is absent: %d", f.renames)
	}
}

func TestListSkipsTempAndPropagatesErrors(t *testing.T) {
	s := newFake(t, "none")
	s.seed("/backups/a/keep.zip", []byte("1"))
	s.seed("/backups/a/keep.zip.0123456789abcdef.partial", []byte("1"))
	s.seed("/backups/a/keep.zip.0123456789abcdef.old", []byte("1"))
	s.seed("/backups/.vaultory-probe-abc", []byte("1"))
	s.seed("/backups/b/c/deep.zip", []byte("123"))
	p := s.provider(t, "none")
	ctx := context.Background()
	list, err := p.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, o := range list {
		keys = append(keys, o.Key)
	}
	if strings.Join(keys, ",") != "a/keep.zip,b/c/deep.zip" {
		t.Fatalf("keys %v", keys)
	}
	sub, err := p.List(ctx, "b")
	if err != nil || len(sub) != 1 || sub[0].Key != "b/c/deep.zip" {
		t.Fatalf("prefix list %+v %v", sub, err)
	}
	none, err := p.List(ctx, "missing")
	if err != nil || len(none) != 0 {
		t.Fatalf("missing prefix must be empty: %+v %v", none, err)
	}
	s.listErr = "421 service going down"
	if _, err := p.List(ctx, ""); err == nil {
		t.Fatal("real listing errors must be returned")
	}
}

func TestInvalidKeysRejected(t *testing.T) {
	p, _ := New(Config{Host: "127.0.0.1", Port: 1, Username: "u", RemoteDir: "/b", TLSMode: "none"}, secretsPW("pw"))
	ctx := context.Background()
	for _, k := range []string{"../x", "a\r\nDELE b", "/abs", "x.partial"} {
		if err := p.Upload(ctx, k, strings.NewReader("x"), 1); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("Upload(%q): %v", k, err)
		}
		if _, err := p.Stat(ctx, k); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("Stat(%q): %v", k, err)
		}
		if err := p.Delete(ctx, k); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("Delete(%q): %v", k, err)
		}
	}
	if _, err := p.List(ctx, "../x"); !errors.Is(err, storage.ErrInvalidKey) {
		t.Errorf("List: %v", err)
	}
}

func TestCancelBeforeConnect(t *testing.T) {
	s := newFake(t, "none")
	p := s.provider(t, "none")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Upload(ctx, "x.zip", strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

type cancelReader struct {
	cancel context.CancelFunc
	n      int
}

func (c *cancelReader) Read(b []byte) (int, error) {
	if c.n++; c.n == 2 {
		c.cancel()
	}
	for i := range b {
		b[i] = 'x'
	}
	if len(b) > 1024 {
		b = b[:1024]
	}
	return len(b), nil
}

func TestCancelMidUploadCleansUp(t *testing.T) {
	s := newFake(t, "none")
	p := s.provider(t, "none")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	err := p.Upload(ctx, "x.zip", &cancelReader{cancel: cancel}, -1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancel not prompt")
	}
	if n := s.names(); len(n) != 0 {
		t.Fatalf("temp not cleaned after cancel: %v", n)
	}
	s.waitClosed(t)
}

func TestIdleTimeoutOnStalledServer(t *testing.T) {
	s := newFake(t, "none")
	p := s.provider(t, "none")
	p.idleTimeout = 200 * time.Millisecond
	// reader yang memblokir lebih lama dari idle timeout tidak memengaruhi koneksi kontrol,
	// tetapi server mati total harus memicu error, bukan menggantung.
	s.ln.Close()
	done := make(chan error, 1)
	go func() { done <- p.Test(context.Background()) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hung")
	}
}

func TestZeroByteUploadOverTLS(t *testing.T) {
	for _, mode := range []string{"explicit", "implicit"} {
		s := newFake(t, mode)
		p := s.provider(t, mode)
		if err := p.Upload(context.Background(), "empty.bin", bytes.NewReader(nil), 0); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if b, ok := s.file("/backups/empty.bin"); !ok || len(b) != 0 {
			t.Fatalf("%s: stored %v %v", mode, b, ok)
		}
	}
}

func TestLargeUpload(t *testing.T) {
	s := newFake(t, "explicit")
	p := s.provider(t, "explicit")
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	if err := p.Upload(context.Background(), "big.bin", io.NopCloser(bytes.NewReader(data)), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.file("/backups/big.bin"); !bytes.Equal(b, data) {
		t.Fatal("content mismatch")
	}
	s.waitClosed(t)
}
