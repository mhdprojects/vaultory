package ftp

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer adalah server FTP minimal dalam-proses (memori) untuk test offline.
type fakeServer struct {
	t        *testing.T
	ln       net.Listener
	tlsCfg   *tls.Config
	implicit bool
	user     string
	pass     string

	// perilaku yang bisa diatur test
	noMLST          bool
	noEPSV          bool
	noOverwrite     bool   // RNTO ke nama yang ada ditolak
	failRNTOPartial bool   // RNTO dari *.partial ke nama yang sudah ada gagal
	truncateStor    bool   // STOR menyimpan 1 byte lebih sedikit
	pasvIP          string // IP palsu di balasan PASV, format "a,b,c,d"
	listErr         string // balasan error untuk LIST/MLSD
	noSize          bool

	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
	log   []string

	open atomic.Int32 // koneksi kontrol dan data yang masih terbuka
	pasv atomic.Int32 // jumlah koneksi data yang diterima
}

func newFake(t *testing.T, mode string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{t: t, ln: ln, user: "bob", pass: "pw", files: map[string][]byte{}, dirs: map[string]bool{"/": true}}
	if mode != "none" {
		s.tlsCfg = testTLSConfig(t)
		s.implicit = mode == "implicit"
	}
	t.Cleanup(func() { ln.Close() })
	go s.serve()
	return s
}

var (
	certOnce sync.Once
	certVal  tls.Certificate
	certPool *x509.CertPool
)

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	certOnce.Do(func() {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tpl := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		if err != nil {
			panic(err)
		}
		certVal = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		leaf, _ := x509.ParseCertificate(der)
		certPool = x509.NewCertPool()
		certPool.AddCert(leaf)
	})
	return certVal, certPool
}

func testTLSConfig(t *testing.T) *tls.Config {
	c, _ := testCert(t)
	return &tls.Config{Certificates: []tls.Certificate{c}, MinVersion: tls.VersionTLS12}
}

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) provider(t *testing.T, mode string, mut ...func(*Config)) *Provider {
	t.Helper()
	cfg := Config{Host: "127.0.0.1", Port: s.port(), Username: "bob", RemoteDir: "/backups", TLSMode: mode}
	for _, m := range mut {
		m(&cfg)
	}
	p, err := New(cfg, secretsPW("pw"))
	if err != nil {
		t.Fatal(err)
	}
	_, pool := testCert(t)
	p.rootCAs = pool
	p.grace = 300 * time.Millisecond
	return p
}

func (s *fakeServer) seed(name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for d := path.Dir(name); d != "/"; d = path.Dir(d) {
		s.dirs[d] = true
	}
	s.files[name] = data
}

func (s *fakeServer) file(name string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.files[name]
	return b, ok
}

func (s *fakeServer) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for n := range s.files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (s *fakeServer) logged(cmd string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.log {
		if strings.HasPrefix(l, cmd) {
			return true
		}
	}
	return false
}

func (s *fakeServer) waitClosed(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s.open.Load() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d server-side connections still open", s.open.Load())
}

func (s *fakeServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.open.Add(1)
		go func() {
			defer s.open.Add(-1)
			s.handle(c)
		}()
	}
}

type fakeConn struct {
	s    *fakeServer
	c    net.Conn
	r    *bufio.Reader
	prot bool
	rnfr string
	pl   net.Listener
	user string
	auth bool
}

func (f *fakeConn) reply(format string, a ...any) {
	fmt.Fprintf(f.c, format+"\r\n", a...)
}

func (s *fakeServer) handle(c net.Conn) {
	defer c.Close()
	f := &fakeConn{s: s, c: c}
	if s.implicit {
		f.c = tls.Server(c, s.tlsCfg)
	}
	f.r = bufio.NewReader(f.c)
	f.reply("220 fake ready")
	for {
		line, err := f.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, arg, _ := strings.Cut(line, " ")
		cmd = strings.ToUpper(cmd)
		s.mu.Lock()
		if cmd != "PASS" {
			s.log = append(s.log, line)
		}
		s.mu.Unlock()
		if !f.dispatch(cmd, arg) {
			return
		}
	}
}

func (f *fakeConn) dataConn() (net.Conn, bool) {
	if f.pl == nil {
		f.reply("425 use PASV first")
		return nil, false
	}
	defer func() { f.pl.Close(); f.pl = nil }()
	if tl, ok := f.pl.(*net.TCPListener); ok {
		tl.SetDeadline(time.Now().Add(5 * time.Second))
	}
	dc, err := f.pl.Accept()
	if err != nil {
		f.reply("425 cannot open data connection")
		return nil, false
	}
	f.s.open.Add(1)
	f.s.pasv.Add(1)
	if f.prot {
		dc = tls.Server(dc, f.s.tlsCfg)
	}
	return &countedConn{Conn: dc, s: f.s}, true
}

type countedConn struct {
	net.Conn
	s    *fakeServer
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.s.open.Add(-1) })
	return c.Conn.Close()
}

func entryLine(f *fakeConn, name string, size int, dir bool) string {
	if !f.s.noMLST {
		typ := "file"
		if dir {
			typ = "dir"
		}
		return fmt.Sprintf("type=%s;size=%d;modify=20260102030405; %s", typ, size, name)
	}
	perm := "-rw-r--r--"
	if dir {
		perm = "drwxr-xr-x"
	}
	return fmt.Sprintf("%s 1 u g %d Jan 02 2026 %s", perm, size, name)
}

func (f *fakeConn) children(dir string) []string {
	s := f.s
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for d := range s.dirs {
		if d != "/" && path.Dir(d) == dir {
			out = append(out, entryLine(f, path.Base(d), 0, true))
		}
	}
	for n, b := range s.files {
		if path.Dir(n) == dir {
			out = append(out, entryLine(f, path.Base(n), len(b), false))
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeConn) dispatch(cmd, arg string) bool {
	s := f.s
	if !f.auth && cmd != "USER" && cmd != "PASS" && cmd != "AUTH" && cmd != "QUIT" && cmd != "FEAT" && cmd != "PBSZ" {
		f.reply("530 login first")
		return true
	}
	switch cmd {
	case "AUTH":
		if s.tlsCfg == nil {
			f.reply("502 no tls")
			return true
		}
		f.reply("234 go ahead")
		f.c = tls.Server(f.c, s.tlsCfg)
		f.r = bufio.NewReader(f.c)
	case "USER":
		f.user = arg
		f.reply("331 password please")
	case "PASS":
		if f.user == s.user && arg == s.pass {
			f.auth = true
			f.reply("230 ok")
		} else {
			f.reply("530 Login incorrect")
		}
	case "FEAT":
		f.reply("211-Features:")
		if !s.noMLST {
			f.reply(" MLST type*;size*;modify*;")
		}
		f.reply(" MDTM")
		f.reply(" UTF8")
		f.reply("211 End")
	case "OPTS", "PBSZ", "TYPE":
		f.reply("200 ok")
	case "PROT":
		f.prot = arg == "P"
		f.reply("200 ok")
	case "QUIT":
		f.reply("221 bye")
		return false
	case "NOOP":
		f.reply("200 ok")
	case "CWD":
		s.mu.Lock()
		ok := s.dirs[path.Clean(arg)]
		s.mu.Unlock()
		if ok {
			f.reply("250 ok")
		} else {
			f.reply("550 no such directory")
		}
	case "MKD":
		s.mu.Lock()
		p := path.Clean(arg)
		if !s.dirs[path.Dir(p)] {
			s.mu.Unlock()
			f.reply("550 parent missing")
			return true
		}
		s.dirs[p] = true
		s.mu.Unlock()
		f.reply("257 created")
	case "EPSV", "PASV":
		if cmd == "EPSV" && s.noEPSV {
			f.reply("502 not implemented")
			return true
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			f.reply("425 no")
			return true
		}
		if f.pl != nil {
			f.pl.Close()
		}
		f.pl = ln
		port := ln.Addr().(*net.TCPAddr).Port
		if cmd == "EPSV" {
			f.reply("229 Entering Extended Passive Mode (|||%d|)", port)
		} else {
			ip := "127,0,0,1"
			if s.pasvIP != "" {
				ip = s.pasvIP
			}
			f.reply("227 Entering Passive Mode (%s,%d,%d)", ip, port/256, port%256)
		}
	case "STOR":
		p := path.Clean(arg)
		s.mu.Lock()
		okDir := s.dirs[path.Dir(p)]
		s.mu.Unlock()
		if !okDir {
			f.reply("550 no such directory")
			return true
		}
		f.reply("150 go")
		dc, ok := f.dataConn()
		if !ok {
			return true
		}
		b, err := io.ReadAll(dc)
		dc.Close()
		if err != nil {
			f.reply("426 aborted")
			return true
		}
		if s.truncateStor && len(b) > 0 {
			b = b[:len(b)-1]
		}
		s.mu.Lock()
		s.files[p] = b
		s.mu.Unlock()
		f.reply("226 done")
	case "LIST", "MLSD":
		if s.listErr != "" {
			f.reply("%s", s.listErr)
			return true
		}
		dir := path.Clean(arg)
		s.mu.Lock()
		ok := s.dirs[dir]
		s.mu.Unlock()
		if !ok {
			f.reply("550 no such directory")
			return true
		}
		f.reply("150 listing")
		dc, ok := f.dataConn()
		if !ok {
			return true
		}
		for _, l := range f.children(dir) {
			fmt.Fprintf(dc, "%s\r\n", l)
		}
		dc.Close()
		f.reply("226 done")
	case "MLST":
		if s.noMLST {
			f.reply("502 not implemented")
			return true
		}
		p := path.Clean(arg)
		s.mu.Lock()
		b, isFile := s.files[p]
		isDir := s.dirs[p]
		s.mu.Unlock()
		switch {
		case isFile:
			f.reply("250-details\r\n %s\r\n250 End", entryLine(f, p, len(b), false))
		case isDir:
			f.reply("250-details\r\n %s\r\n250 End", entryLine(f, p, 0, true))
		default:
			f.reply("550 not found")
		}
	case "SIZE":
		p := path.Clean(arg)
		b, ok := s.file(p)
		if s.noSize {
			f.reply("502 not implemented")
		} else if !ok {
			f.reply("550 not a regular file")
		} else {
			f.reply("213 %d", len(b))
		}
	case "MDTM":
		if _, ok := s.file(path.Clean(arg)); ok {
			f.reply("213 20260102030405")
		} else {
			f.reply("550 not found")
		}
	case "DELE":
		p := path.Clean(arg)
		s.mu.Lock()
		_, ok := s.files[p]
		delete(s.files, p)
		s.mu.Unlock()
		if ok {
			f.reply("250 deleted")
		} else {
			f.reply("550 not found")
		}
	case "RNFR":
		p := path.Clean(arg)
		if _, ok := s.file(p); !ok {
			f.reply("550 not found")
			return true
		}
		f.rnfr = p
		f.reply("350 ready")
	case "RNTO":
		to := path.Clean(arg)
		s.mu.Lock()
		defer s.mu.Unlock()
		b, ok := s.files[f.rnfr]
		if !ok {
			f.reply("503 RNFR first")
			return true
		}
		_, exists := s.files[to]
		if exists && (s.noOverwrite || (s.failRNTOPartial && strings.HasSuffix(f.rnfr, partialSuffix))) {
			f.reply("550 target exists")
			return true
		}
		delete(s.files, f.rnfr)
		s.files[to] = b
		f.rnfr = ""
		f.reply("250 renamed")
	default:
		f.reply("502 %s not implemented", cmd)
	}
	return true
}

func itoa(i int) string { return strconv.Itoa(i) }
