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
	oldSuffix      = ".old"
	probeName      = ".vaultory-probe"
	maxNameLen     = 255
	maxSuffixLen   = 1 + 16 + len(partialSuffix) // "." + 16 hex + ".partial" (terpanjang)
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

// remote memetakan key ke path server. Segmen terakhir tidak boleh memakai nama yang dicadangkan
// (.partial, .old, awalan probe) dan harus muat dengan akhiran sementara terpanjang dalam 255 byte.
func (p *Provider) remote(key string) (string, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", err
	}
	last := path.Base(k)
	if strings.HasSuffix(last, partialSuffix) || strings.HasSuffix(last, oldSuffix) || strings.HasPrefix(last, probeName) {
		return "", fmt.Errorf("%w: reserved name %q", storage.ErrInvalidKey, last)
	}
	if len(last)+maxSuffixLen > maxNameLen {
		return "", fmt.Errorf("%w: final segment too long for sftp temp names", storage.ErrInvalidKey)
	}
	return path.Join(p.cfg.RemoteDir, k), nil
}

func randHex() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// mkdirAll0700 membuat direktori beserta induknya; direktori yang baru dibuat di-chmod 0700
// (best effort, server yang tidak mendukung diabaikan).
func mkdirAll0700(c *pkgsftp.Client, dir string) error {
	var created []string
	for d := dir; d != "/" && d != "." && d != ""; d = path.Dir(d) {
		if st, err := c.Stat(d); err == nil && st.IsDir() {
			break
		}
		created = append(created, d)
	}
	if err := c.MkdirAll(dir); err != nil {
		return err
	}
	for _, d := range created {
		_ = c.Chmod(d, 0o700)
	}
	return nil
}

func (p *Provider) Test(ctx context.Context) error {
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := mkdirAll0700(c, p.cfg.RemoteDir); err != nil {
		return fmt.Errorf("cannot create remote_dir: %w", err)
	}
	probe := path.Join(p.cfg.RemoteDir, probeName+"-"+randHex())
	f, err := c.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return fmt.Errorf("remote_dir is not writable: %w", err)
	}
	cerr := f.Close()
	rerr := c.Remove(probe)
	if cerr != nil {
		return fmt.Errorf("remote_dir is not writable: %w", cerr)
	}
	return rerr
}

func tempName(full string) string {
	return full + "." + randHex() + partialSuffix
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
	if err := mkdirAll0700(c, path.Dir(full)); err != nil {
		return err
	}
	tmp := tempName(full)
	f, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	_ = c.Chmod(tmp, 0o600) // best effort; server yang tidak mendukung setstat diabaikan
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

// replaceClient adalah bagian klien SFTP yang dipakai replace (memudahkan pengujian).
type replaceClient interface {
	HasExtension(name string) (string, bool)
	PosixRename(oldname, newname string) error
	Rename(oldname, newname string) error
	Stat(p string) (os.FileInfo, error)
	Remove(p string) error
}

// isExistsErr: rename SFTP v3 ke target yang sudah ada dilaporkan server sebagai SSH_FX_FAILURE (kode 4)
// atau, pada server tertentu, error exist. NotExist/permission/koneksi bukan kasus ini.
func isExistsErr(err error) bool {
	if errors.Is(err, fs.ErrExist) {
		return true
	}
	var se *pkgsftp.StatusError
	return errors.As(err, &se) && se.Code == 4
}

// replace mengganti full dengan tmp. Bila server mendukung posix-rename, hanya itu yang dipakai (atomik,
// tanpa fallback). Tanpa ekstensi, rename ke target yang ada ditolak; jika target memang ada dan error
// bertipe "exists", target dipindah dulu ke <full>.<hex>.old, tmp di-rename ke full, lalu .old dihapus.
// Bila rename kedua gagal, .old dikembalikan sehingga objek lama tidak hilang.
func replace(c replaceClient, tmp, full string) error {
	if _, ok := c.HasExtension(posixRenameExt); ok {
		return c.PosixRename(tmp, full)
	}
	err := c.Rename(tmp, full)
	if err == nil || !isExistsErr(err) {
		return err
	}
	if st, serr := c.Stat(full); serr != nil || st.IsDir() {
		return err
	}
	old := full + "." + randHex() + oldSuffix
	if rerr := c.Rename(full, old); rerr != nil {
		return rerr
	}
	if rerr := c.Rename(tmp, full); rerr != nil {
		_ = c.Rename(old, full) // best effort: pulihkan objek lama
		return rerr
	}
	_ = c.Remove(old)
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
	if _, err := c.Stat(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	base := strings.TrimSuffix(p.cfg.RemoteDir, "/") + "/"
	var out []storage.Object
	w := c.Walk(root)
	for w.Step() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := w.Err(); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // entri hilang di tengah walk (upload/replace bersamaan)
			}
			return nil, err
		}
		st := w.Stat()
		name := path.Base(w.Path())
		if st.IsDir() || !st.Mode().IsRegular() || strings.HasSuffix(name, partialSuffix) || strings.HasSuffix(name, oldSuffix) || strings.HasPrefix(name, probeName) {
			continue
		}
		out = append(out, storage.Object{Key: strings.TrimPrefix(w.Path(), base), Size: st.Size(), ModTime: st.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
