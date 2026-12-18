// Package sftp mengimplementasikan provider SFTP dengan verifikasi host key wajib.
package sftp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

const (
	partialSuffix  = ".partial"
	probeName      = ".vaultory-probe"
	posixRenameExt = "posix-rename@openssh.com"
	// cancelGrace adalah waktu tambahan setelah ctx dibatalkan sebelum koneksi dipaksa tutup,
	// agar pembersihan file sementara sempat berjalan.
	cancelGrace = 10 * time.Second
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
	cfg.HostKeyFingerprint = strings.TrimSpace(cfg.HostKeyFingerprint)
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
			// Pesan error sengaja generik: jangan pernah memuat materi kunci/passphrase.
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				return nil, errors.New("sftp: private key is encrypted; a passphrase is required")
			}
			return nil, errors.New("sftp: invalid private key or passphrase")
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	default:
		return nil, errors.New(`sftp: auth must be "password" or "key"`)
	}
	return &Provider{cfg: cfg, auth: auth, timeout: 15 * time.Second}, nil
}

// dialSSH membuka koneksi lewat SafeDialer dan menjalankan handshake dengan batas waktu
// serta mengikuti pembatalan ctx. Koneksi selalu ditutup bila gagal.
func dialSSH(ctx context.Context, host string, port int, cfg *ssh.ClientConfig, timeout time.Duration) (*ssh.Client, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := storage.SafeDialer(timeout).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if !stop() && err == nil {
		// ctx dibatalkan tepat saat handshake selesai; koneksi sudah ditutup.
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

// ScanHostKey terhubung hanya untuk membaca host key server dan mengembalikan fingerprint SHA256
// (untuk dikonfirmasi user). Tidak ada autentikasi: callback menghentikan handshake sebelum tahap auth,
// sehingga tidak ada kredensial yang dikirim. Dial memakai SafeDialer.
func ScanHostKey(ctx context.Context, host string, port int) (string, error) {
	if host == "" || port < 1 || port > 65535 {
		return "", errors.New("sftp: host and valid port are required")
	}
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

func (p *Provider) connect(ctx context.Context) (*pkgsftp.Client, func(), error) {
	var hkErr *storage.HostKeyError
	cfg := &ssh.ClientConfig{
		User: p.cfg.Username,
		Auth: p.auth,
		// Verifikasi host key wajib: tanpa fingerprint terpin atau bila berbeda, koneksi ditolak
		// sebelum tahap autentikasi, sehingga kredensial tidak pernah dikirim ke host tak tepercaya.
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp := ssh.FingerprintSHA256(key)
			if p.cfg.HostKeyFingerprint == "" {
				hkErr = &storage.HostKeyError{Fingerprint: fp}
				return hkErr
			}
			if fp != p.cfg.HostKeyFingerprint {
				hkErr = &storage.HostKeyError{Fingerprint: fp, Mismatch: true}
				return hkErr
			}
			return nil
		},
		Timeout: p.timeout,
	}
	sc, err := dialSSH(ctx, p.cfg.Host, p.cfg.Port, cfg, p.timeout)
	if err != nil {
		if hkErr != nil {
			return nil, nil, hkErr
		}
		return nil, nil, err
	}
	cl, err := pkgsftp.NewClient(sc)
	if err != nil {
		sc.Close()
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		// Beri waktu singkat untuk pembersihan, lalu paksa tutup agar operasi macet tidak menggantung.
		t := time.NewTimer(cancelGrace)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
			sc.Close()
		}
	}()
	return cl, func() { close(done); cl.Close(); sc.Close() }, nil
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
	probe := path.Join(p.cfg.RemoteDir, probeName)
	f, err := c.Create(probe)
	if err != nil {
		return fmt.Errorf("remote_dir is not writable: %w", err)
	}
	if err := f.Close(); err != nil {
		c.Remove(probe)
		return fmt.Errorf("remote_dir is not writable: %w", err)
	}
	return c.Remove(probe)
}

func tempName(full string) string {
	var b [8]byte
	rand.Read(b[:])
	return full + "." + hex.EncodeToString(b[:]) + partialSuffix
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
	tmp := tempName(full)
	f, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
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
	if err := ctx.Err(); err != nil {
		c.Remove(tmp)
		return err
	}
	st, err := c.Stat(tmp)
	if err != nil {
		c.Remove(tmp)
		return err
	}
	if st.Size() != n {
		c.Remove(tmp)
		return fmt.Errorf("sftp: remote size %d, expected %d", st.Size(), n)
	}
	if err := replace(c, tmp, full); err != nil {
		c.Remove(tmp)
		return err
	}
	return nil
}

// replace mengganti full dengan tmp secara atomik bila server mendukung posix-rename.
// Server tanpa ekstensi itu menolak rename ke nama yang sudah ada; pada kasus itu full dihapus
// lalu rename diulang (tidak atomik, hanya fallback).
func replace(c *pkgsftp.Client, tmp, full string) error {
	if _, ok := c.HasExtension(posixRenameExt); ok {
		if err := c.PosixRename(tmp, full); err == nil {
			return nil
		}
	}
	if err := c.Rename(tmp, full); err == nil {
		return nil
	}
	if err := c.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return c.Rename(tmp, full)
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
	base := strings.TrimSuffix(p.cfg.RemoteDir, "/") + "/"
	var out []storage.Object
	w := c.Walk(root)
	for w.Step() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if w.Err() != nil {
			continue
		}
		st := w.Stat()
		if st.IsDir() || !st.Mode().IsRegular() || strings.HasSuffix(w.Path(), partialSuffix) || path.Base(w.Path()) == probeName {
			continue
		}
		out = append(out, storage.Object{Key: strings.TrimPrefix(w.Path(), base), Size: st.Size(), ModTime: st.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
