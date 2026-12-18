// Package ftp mengimplementasikan provider FTP/FTPS (explicit dan implicit TLS).
//
// Keamanan:
//   - Semua koneksi, kontrol maupun data, dibuka lewat storage.SafeDialer (library
//     github.com/jlaffaye/ftp dipakai dengan DialWithDialFunc yang berlaku untuk keduanya).
//   - Alamat IP pada balasan PASV diabaikan: koneksi data selalu ke IP koneksi kontrol
//     (anti FTP bounce / SSRF). Opsi trustPasvIP tidak pernah dinyalakan.
//   - Mode TLS "none" mengirim username, password, dan data tanpa enkripsi (Insecure() == true;
//     UI wajib menampilkan peringatan). Mode TLS lain memverifikasi sertifikat server kecuali
//     tls_insecure_skip_verify dinyalakan eksplisit (default mati).
package ftp

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	jftp "github.com/jlaffaye/ftp"

	"vaultory/internal/storage"
)

const (
	partialSuffix = ".partial"
	oldSuffix     = ".old"
	probeName     = ".vaultory-probe"
	maxNameLen    = 255
	maxSuffixLen  = 1 + 16 + len(partialSuffix)
	maxListDepth  = 64
	// cancelGrace adalah waktu tambahan setelah ctx dibatalkan (saat koneksi sudah siap) sebelum
	// koneksi dipaksa tutup, agar pembersihan file sementara sempat berjalan.
	cancelGrace = 10 * time.Second
)

type Config struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	RemoteDir string `json:"remote_dir"`
	TLSMode   string `json:"tls_mode"` // "none" | "explicit" | "implicit"
	// TLSInsecureSkipVerify mematikan verifikasi sertifikat server (rentan MITM). Default mati;
	// hanya untuk server dengan sertifikat self-signed yang tidak bisa dipercaya dengan cara lain.
	TLSInsecureSkipVerify bool `json:"tls_insecure_skip_verify"`
}

type Provider struct {
	cfg Config
	pw  string

	dialTimeout time.Duration
	idleTimeout time.Duration
	grace       time.Duration
	rootCAs     *x509.CertPool // hanya untuk test
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func New(cfg Config, sec storage.Secrets) (*Provider, error) {
	if cfg.Host == "" || cfg.Username == "" {
		return nil, errors.New("ftp: host and username are required")
	}
	if hasControl(cfg.Host) || strings.ContainsAny(cfg.Host, " /\\") {
		return nil, errors.New("ftp: invalid host")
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
	if cfg.TLSMode == "none" && cfg.TLSInsecureSkipVerify {
		return nil, errors.New(`ftp: tls_insecure_skip_verify requires tls_mode "explicit" or "implicit"`)
	}
	if sec.Password == "" {
		return nil, errors.New("ftp: password is required")
	}
	// Cegah injeksi perintah (CR/LF) lewat USER/PASS/CWD.
	if hasControl(cfg.Username) || hasControl(sec.Password) || hasControl(cfg.RemoteDir) {
		return nil, errors.New("ftp: username, password and remote_dir must not contain control characters")
	}
	cfg.RemoteDir = path.Clean(cfg.RemoteDir)
	return &Provider{
		cfg: cfg, pw: sec.Password,
		dialTimeout: 15 * time.Second, idleTimeout: 60 * time.Second, grace: cancelGrace,
	}, nil
}

// Insecure true bila kredensial/data dikirim tanpa enkripsi atau verifikasi sertifikat dimatikan
// (UI wajib menampilkan peringatan).
func (p *Provider) Insecure() bool {
	return p.cfg.TLSMode == "none" || p.cfg.TLSInsecureSkipVerify
}

// remote memetakan key ke path server. Segmen terakhir tidak boleh memakai nama yang dicadangkan
// dan harus muat dengan akhiran sementara terpanjang dalam 255 byte.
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
		return "", fmt.Errorf("%w: final segment too long for ftp temp names", storage.ErrInvalidKey)
	}
	full := path.Join(p.cfg.RemoteDir, k)
	if !strings.HasPrefix(full, strings.TrimSuffix(p.cfg.RemoteDir, "/")+"/") {
		return "", fmt.Errorf("%w: escapes remote_dir", storage.ErrInvalidKey)
	}
	return full, nil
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

func randHex() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// idleConn memperbarui deadline baca/tulis pada setiap operasi sehingga koneksi macet tidak menggantung.
type idleConn struct {
	net.Conn
	d time.Duration
}

func (c *idleConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.d))
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.d))
	return c.Conn.Write(b)
}

// session menampung semua koneksi (kontrol dan data) satu operasi agar bisa ditutup paksa.
type session struct {
	p        *Provider
	ctx      context.Context
	tlsCfg   *tls.Config
	ready    atomic.Bool
	mu       sync.Mutex
	conns    []net.Conn
	closed   bool
	ctrlDone bool
}

func (s *session) closeAll() {
	s.mu.Lock()
	s.closed = true
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// dial dipakai library untuk koneksi kontrol (panggilan pertama) dan semua koneksi data.
// Selalu lewat SafeDialer; TLS dipasang di sini karena library tidak membungkus hasil dial kustom.
func (s *session) dial(_, address string) (net.Conn, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := storage.SafeDialer(s.p.dialTimeout).DialContext(s.ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		raw.Close()
		return nil, errors.New("ftp: connection closed")
	}
	s.conns = append(s.conns, raw)
	isControl := !s.ctrlDone
	s.ctrlDone = true
	s.mu.Unlock()

	var c net.Conn = &idleConn{Conn: raw, d: s.p.idleTimeout}
	switch {
	case s.tlsCfg == nil:
		return c, nil
	case isControl && s.p.cfg.TLSMode == "explicit":
		return c, nil // di-upgrade oleh library setelah AUTH TLS
	default:
		return tls.Client(c, s.tlsCfg), nil
	}
}

func (s *session) onCancel() {
	if !s.ready.Load() {
		s.closeAll()
		return
	}
	time.AfterFunc(s.p.grace, s.closeAll)
}

func (p *Provider) connect(ctx context.Context) (*jftp.ServerConn, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s := &session{p: p, ctx: ctx}
	opts := []jftp.DialOption{jftp.DialWithDialFunc(s.dial)}
	if p.cfg.TLSMode != "none" {
		s.tlsCfg = &tls.Config{
			ServerName:         p.cfg.Host,
			MinVersion:         tls.VersionTLS12,
			RootCAs:            p.rootCAs,
			ClientSessionCache: tls.NewLRUClientSessionCache(8), // sebagian server mewajibkan resumption pada data conn
			InsecureSkipVerify: p.cfg.TLSInsecureSkipVerify,     //nolint:gosec // opt-in eksplisit per akun, default mati
		}
		if p.cfg.TLSMode == "explicit" {
			opts = append(opts, jftp.DialWithExplicitTLS(s.tlsCfg))
		} else {
			opts = append(opts, jftp.DialWithTLS(s.tlsCfg))
		}
	}
	stop := context.AfterFunc(ctx, s.onCancel)
	fail := func(err error) (*jftp.ServerConn, func(), error) {
		stop()
		s.closeAll()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	addr := net.JoinHostPort(p.cfg.Host, strconv.Itoa(p.cfg.Port))
	c, err := jftp.Dial(addr, opts...)
	if err != nil {
		return fail(err)
	}
	if err := c.Login(p.cfg.Username, p.pw); err != nil {
		return fail(fmt.Errorf("ftp: login failed: %w", err))
	}
	s.ready.Store(true)
	return c, func() {
		stop()
		_ = c.Quit()
		s.closeAll()
	}, nil
}

func isNotExist(err error) bool {
	var te *textproto.Error
	return errors.As(err, &te) && te.Code == 550
}

// mkdirAll membuat direktori berurutan; direktori yang sudah ada dilewati (dicek lewat CWD).
func mkdirAll(c *jftp.ServerConn, dirs []string) error {
	for _, d := range dirs {
		if err := c.ChangeDir(d); err == nil {
			continue
		}
		if err := c.MakeDir(d); err != nil {
			if c.ChangeDir(d) != nil {
				return fmt.Errorf("mkdir %s: %w", d, err)
			}
		}
	}
	return nil
}

func (p *Provider) Test(ctx context.Context) error {
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := mkdirAll(c, dirChain(p.cfg.RemoteDir, path.Join(p.cfg.RemoteDir, "x"))); err != nil {
		return fmt.Errorf("cannot create remote_dir: %w", err)
	}
	probe := path.Join(p.cfg.RemoteDir, probeName+"-"+randHex())
	if err := c.Stor(probe, strings.NewReader("ok")); err != nil {
		_ = c.Delete(probe)
		return fmt.Errorf("remote_dir is not writable: %w", err)
	}
	return c.Delete(probe)
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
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
	if err := mkdirAll(c, dirChain(p.cfg.RemoteDir, full)); err != nil {
		return err
	}
	tmp := full + "." + randHex() + partialSuffix
	cr := &countReader{r: storage.CtxReader(ctx, r)}
	if err := c.Stor(tmp, cr); err != nil {
		_ = c.Delete(tmp)
		return err
	}
	if size >= 0 && cr.n != size {
		_ = c.Delete(tmp)
		return fmt.Errorf("ftp: wrote %d bytes, expected %d", cr.n, size)
	}
	if err := ctx.Err(); err != nil {
		_ = c.Delete(tmp)
		return err
	}
	got, err := c.FileSize(tmp)
	if err != nil {
		_ = c.Delete(tmp)
		return fmt.Errorf("ftp: cannot verify uploaded size (SIZE): %w", err)
	}
	if got != cr.n {
		_ = c.Delete(tmp)
		return fmt.Errorf("ftp: remote size %d, expected %d", got, cr.n)
	}
	if err := replace(c, tmp, full); err != nil {
		_ = c.Delete(tmp)
		return err
	}
	return nil
}

// replaceClient adalah bagian klien FTP yang dipakai replace.
type replaceClient interface {
	Rename(from, to string) error
	FileSize(path string) (int64, error)
	Delete(path string) error
}

// replace mengganti full dengan tmp tanpa pernah menghapus objek lama sebelum penggantinya terpasang.
// Rename langsung dicoba dulu (kebanyakan server menimpa). Bila gagal dan target ada, target dipindah ke
// <full>.<hex>.old, tmp di-rename ke full, lalu .old dihapus; bila rename kedua gagal, .old dikembalikan.
func replace(c replaceClient, tmp, full string) error {
	err := c.Rename(tmp, full)
	if err == nil {
		return nil
	}
	if _, serr := c.FileSize(full); serr != nil {
		return err // target tidak ada: kegagalan lain
	}
	old := full + "." + randHex() + oldSuffix
	if rerr := c.Rename(full, old); rerr != nil {
		return rerr
	}
	if rerr := c.Rename(tmp, full); rerr != nil {
		_ = c.Rename(old, full) // best effort: pulihkan objek lama
		return rerr
	}
	_ = c.Delete(old)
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
	e, err := c.GetEntry(full) // MLST; server tanpa MLST menjawab 502 dan jatuh ke SIZE/MDTM
	if err == nil {
		if e.Type != jftp.EntryTypeFile {
			return storage.Object{}, storage.ErrNotFound
		}
		return storage.Object{Key: key, Size: int64(e.Size), ModTime: e.Time}, nil
	}
	if isNotExist(err) {
		return storage.Object{}, storage.ErrNotFound
	}
	n, err := c.FileSize(full)
	if err != nil {
		if isNotExist(err) {
			return storage.Object{}, storage.ErrNotFound
		}
		return storage.Object{}, err
	}
	var mt time.Time
	if t, terr := c.GetTime(full); terr == nil {
		mt = t
	}
	return storage.Object{Key: key, Size: n, ModTime: mt}, nil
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
	err = c.Delete(full)
	if err == nil {
		return nil
	}
	// 550 berarti tidak ada ATAU ditolak; hanya anggap idempoten bila objek memang tidak ada.
	if isNotExist(err) {
		if _, serr := c.FileSize(full); serr != nil && isNotExist(serr) {
			return nil
		}
	}
	return err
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
	c, closeFn, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	base := strings.TrimSuffix(p.cfg.RemoteDir, "/") + "/"
	var out []storage.Object
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxListDepth {
			return errors.New("ftp: directory tree too deep")
		}
		entries, err := c.List(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name
			if name == "." || name == ".." || name == "" {
				continue
			}
			if strings.ContainsAny(name, "/\\") {
				return fmt.Errorf("ftp: server returned unsafe entry name in %s", dir)
			}
			full := path.Join(dir, name)
			switch e.Type {
			case jftp.EntryTypeFolder:
				if err := walk(full, depth+1); err != nil {
					return err
				}
			case jftp.EntryTypeFile:
				if strings.HasSuffix(name, partialSuffix) || strings.HasSuffix(name, oldSuffix) || strings.HasPrefix(name, probeName) {
					continue
				}
				key := strings.TrimPrefix(full, base)
				if _, kerr := storage.CleanKey(key); kerr != nil {
					continue
				}
				out = append(out, storage.Object{Key: key, Size: int64(e.Size), ModTime: e.Time})
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		// Akar tidak ada = daftar kosong; 550 juga bisa berarti ditolak, jadi pastikan lewat CWD.
		if isNotExist(err) && c.ChangeDir(root) != nil {
			return nil, nil
		}
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
