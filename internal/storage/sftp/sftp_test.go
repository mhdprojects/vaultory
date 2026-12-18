package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		"no host":          func(c *Config, _ *storage.Secrets) { c.Host = "" },
		"bad port":         func(c *Config, _ *storage.Secrets) { c.Port = 0 },
		"port too big":     func(c *Config, _ *storage.Secrets) { c.Port = 70000 },
		"no user":          func(c *Config, _ *storage.Secrets) { c.Username = "" },
		"relative dir":     func(c *Config, _ *storage.Secrets) { c.RemoteDir = "backups" },
		"bad auth":         func(c *Config, _ *storage.Secrets) { c.Auth = "kerberos" },
		"password missing": func(_ *Config, s *storage.Secrets) { s.Password = "" },
		"key missing":      func(c *Config, s *storage.Secrets) { c.Auth = "key"; s.Password = "" },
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
	const garbage = "-----BEGIN OPENSSH PRIVATE KEY-----\nSUPERSECRETKEYMATERIAL\n-----END OPENSSH PRIVATE KEY-----"
	_, err := New(cfg, storage.Secrets{PrivateKey: garbage, Passphrase: "TOPSECRETPASS"})
	if err == nil {
		t.Fatal("garbage key must be rejected at construction")
	}
	if strings.Contains(err.Error(), "SUPERSECRET") || strings.Contains(err.Error(), "TOPSECRETPASS") {
		t.Fatalf("error leaks secret material: %v", err)
	}

	// kunci terenkripsi: tanpa passphrase ditolak, dengan passphrase benar diterima, salah ditolak
	enc, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("pp"))
	if err != nil {
		t.Fatal(err)
	}
	encPEM := string(pem.EncodeToMemory(enc))
	if _, err := New(cfg, storage.Secrets{PrivateKey: encPEM}); err == nil {
		t.Fatal("encrypted key without passphrase must fail")
	}
	if _, err := New(cfg, storage.Secrets{PrivateKey: encPEM, Passphrase: "pp"}); err != nil {
		t.Fatalf("encrypted key with passphrase: %v", err)
	}
	if _, err := New(cfg, storage.Secrets{PrivateKey: encPEM, Passphrase: "wrong"}); err == nil {
		t.Fatal("wrong passphrase must fail")
	}
}

type testServer struct {
	addr        string
	port        int
	fingerprint string
	authTries   *atomic.Int32
}

// startServer menjalankan server SSH+SFTP in-process dengan filesystem di memori (lintas platform).
// Bila posix=false, ekstensi posix-rename tidak ditangani (diperlakukan sebagai rename biasa yang
// menolak target yang sudah ada).
func startServer(t *testing.T, user, pass string, posix bool) testServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	tries := &atomic.Int32{}
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		tries.Add(1)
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
	handlers := pkgsftp.InMemHandler()
	if !posix {
		handlers.FileCmd = struct{ pkgsftp.FileCmder }{handlers.FileCmd}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(conn, cfg, handlers)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return testServer{addr: "127.0.0.1", port: port, fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), authTries: tries}
}

func serveConn(conn net.Conn, cfg *ssh.ServerConfig, h pkgsftp.Handlers) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		conn.Close()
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
					srv := pkgsftp.NewRequestServer(ch, h)
					srv.Serve()
					srv.Close()
					ch.Close()
				}
			}
		}()
	}
}

func newProv(t *testing.T, srv testServer, fp string) *Provider {
	t.Helper()
	p, err := New(Config{Host: srv.addr, Port: srv.port, Username: "bob", RemoteDir: "/backups", Auth: "password", HostKeyFingerprint: fp},
		storage.Secrets{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScanHostKey(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	fp, err := ScanHostKey(context.Background(), srv.addr, srv.port)
	if err != nil || fp != srv.fingerprint {
		t.Fatalf("fp = %q err=%v, want %q", fp, err, srv.fingerprint)
	}
	time.Sleep(50 * time.Millisecond)
	if n := srv.authTries.Load(); n != 0 {
		t.Fatalf("scanner must not authenticate, server saw %d attempts", n)
	}
}

func TestScanHostKeyUsesSafeDialer(t *testing.T) {
	_, err := ScanHostKey(context.Background(), "169.254.169.254", 22)
	if !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("link-local must be blocked, got %v", err)
	}
	p, err := New(Config{Host: "169.254.169.254", Port: 22, Username: "u", RemoteDir: "/b", Auth: "password", HostKeyFingerprint: "SHA256:x"},
		storage.Secrets{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Test(context.Background()); !errors.Is(err, storage.ErrBlockedAddress) {
		t.Fatalf("provider must use SafeDialer, got %v", err)
	}
}

func TestUnknownAndMismatchedHostKeyRejected(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	var hk *storage.HostKeyError
	if err := newProv(t, srv, "").Test(context.Background()); !errors.As(err, &hk) || hk.Fingerprint != srv.fingerprint || hk.Mismatch {
		t.Fatalf("unknown host key: %v", err)
	}
	hk = nil
	if err := newProv(t, srv, "SHA256:WRONG").Test(context.Background()); !errors.As(err, &hk) || !hk.Mismatch || hk.Fingerprint != srv.fingerprint {
		t.Fatalf("mismatch: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := srv.authTries.Load(); n != 0 {
		t.Fatalf("credentials must not be sent to an unverified host, server saw %d attempts", n)
	}
}

func TestRoundTrip(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	p := newProv(t, srv, srv.fingerprint)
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
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if _, err := p.Stat(ctx, "db-a/job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if l, err := p.List(ctx, "nope"); err != nil || len(l) != 0 {
		t.Fatalf("list missing prefix: %v %v", l, err)
	}
	for _, bad := range []string{"../escape.zip", "/abs.zip", "a/../../b", "", "a\\b"} {
		if err := p.Upload(ctx, bad, strings.NewReader("x"), 1); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("key %q must be rejected, got %v", bad, err)
		}
	}
	if _, err := p.List(ctx, "../x"); !errors.Is(err, storage.ErrInvalidKey) {
		t.Errorf("bad prefix must be rejected: %v", err)
	}
}

func TestOverwriteExisting(t *testing.T) {
	for name, posix := range map[string]bool{"posix-rename": true, "fallback": false} {
		t.Run(name, func(t *testing.T) {
			srv := startServer(t, "bob", "pw", posix)
			p := newProv(t, srv, srv.fingerprint)
			ctx := context.Background()
			if err := p.Upload(ctx, "k/a.zip", strings.NewReader("one"), 3); err != nil {
				t.Fatal(err)
			}
			if err := p.Upload(ctx, "k/a.zip", strings.NewReader("three!"), 6); err != nil {
				t.Fatalf("overwrite must succeed: %v", err)
			}
			if o, err := p.Stat(ctx, "k/a.zip"); err != nil || o.Size != 6 {
				t.Fatalf("stat %+v %v", o, err)
			}
			if l, _ := p.List(ctx, ""); len(l) != 1 {
				t.Fatalf("leftover temp files: %+v", l)
			}
		})
	}
}

type errAfterReader struct {
	data string
	err  error
	done bool
}

func (r *errAfterReader) Read(b []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	return copy(b, r.data), nil
}

func TestFailedUploadLeavesNoPartial(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	p := newProv(t, srv, srv.fingerprint)
	ctx := context.Background()
	if err := p.Upload(ctx, "k/a.zip", &errAfterReader{data: "abc", err: errors.New("boom")}, 10); err == nil {
		t.Fatal("reader error must fail upload")
	}
	if err := p.Upload(ctx, "k/b.zip", strings.NewReader("abc"), 10); err == nil {
		t.Fatal("size mismatch must fail upload")
	}
	cctx, cancel := context.WithCancel(ctx)
	if err := p.Upload(cctx, "k/c.zip", &errAfterReader{data: "abc", err: io.EOF}, -1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := p.Upload(cctx, "k/d.zip", strings.NewReader("abc"), 3); err == nil {
		t.Fatal("cancelled ctx must fail")
	}
	// inspeksi langsung nama file di server, termasuk file sementara
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	infos, err := c.ReadDir("/backups/k")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range infos {
		names = append(names, i.Name())
	}
	if len(names) != 1 || names[0] != "c.zip" {
		t.Fatalf("unexpected files after failures: %v", names)
	}
}

func TestListSkipsPartialAndProbe(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	p := newProv(t, srv, srv.fingerprint)
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := c.Create("/backups/x.zip.abcd.partial")
	f.Close()
	closeFn()
	if l, err := p.List(ctx, ""); err != nil || len(l) != 0 {
		t.Fatalf("list = %+v %v", l, err)
	}
}

func TestWrongPasswordFails(t *testing.T) {
	srv := startServer(t, "bob", "pw", true)
	p, _ := New(Config{Host: srv.addr, Port: srv.port, Username: "bob", RemoteDir: "/backups", Auth: "password", HostKeyFingerprint: srv.fingerprint},
		storage.Secrets{Password: "nope-SECRETPW"})
	err := p.Test(context.Background())
	if err == nil {
		t.Fatal("wrong password must fail")
	}
	if strings.Contains(err.Error(), "SECRETPW") {
		t.Fatalf("error leaks password: %v", err)
	}
}

func TestHandshakeTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c // diam: tidak pernah mengirim banner SSH
		}
	}()
	p, _ := New(Config{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Username: "u", RemoteDir: "/b", Auth: "password", HostKeyFingerprint: "SHA256:x"},
		storage.Secrets{Password: "pw"})
	p.timeout = 300 * time.Millisecond
	start := time.Now()
	if err := p.Test(context.Background()); err == nil {
		t.Fatal("stalled handshake must fail")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("handshake timeout not enforced")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	p.timeout = time.Minute
	start = time.Now()
	if err := p.Test(ctx); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("ctx cancel must abort handshake: %v", err)
	}
}
