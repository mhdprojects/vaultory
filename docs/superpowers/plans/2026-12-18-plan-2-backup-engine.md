# Vaultory Plan 2 — Backup Engine & Database Health Check Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pipeline backup lokal yang bisa diuji tanpa HTTP: job database (PostgreSQL/MySQL/MariaDB) atau job file → satu artifact ZIP + SHA-256 di staging; plus pengecek kesehatan database (`health.Checker`) dan penyimpanan riwayatnya.

**Architecture:** Paket kecil tanpa ketergantungan ke storage/HTTP. `process` menjalankan utilitas tanpa shell; `dump` hanya *membangun* spesifikasi proses (argumen, file kredensial sementara); `archive` menulis ZIP streaming; `files` berjalan di pohon direktori dengan aturan include/exclude; `pipeline.Builder` merangkai semuanya dengan dependensi yang bisa diganti di test; `health.Checker` memeriksa tool native + koneksi + kompatibilitas versi.

**Tech Stack:** Go stdlib (`archive/zip`, `os/exec`), `github.com/jackc/pgx/v5` (stdlib driver), `github.com/go-sql-driver/mysql`.

**Prasyarat:** Plan 1 selesai (module `vaultory`, `internal/domain`, `internal/database`, `dbtest`).

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §6, §7.

**Di luar plan ini:** scheduler health berkala (Plan 4, butuh repo koneksi), upload ke storage (Plan 3), worker/antrean (Plan 4). Restore tidak dikerjakan.

**Konvensi:** perintah dijalankan dari `D:\Development\vaultory` dengan Git Bash.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `internal/domain/backup.go` | `DBType`, `DBTarget`, `Stage`, `HealthStatus`, `HealthResult` |
| `internal/backup/process/process.go` | `Run` tanpa shell, stderr terbatas + redaksi, cancel |
| `internal/backup/tools/tools.go` | nama utilitas, `Resolve`, `ParseVersion`, `DetectVersion` |
| `internal/backup/archive/zip.go` | `Writer` ZIP streaming, `Validate`, `SHA256File` |
| `internal/backup/files/config.go` | `Config` file job + `ParseConfig` |
| `internal/backup/files/rules.go` | `Rules` include/exclude |
| `internal/backup/files/walk.go` | `Walk` dengan kebijakan symlink/hidden |
| `internal/backup/dump/dump.go` | `Build` (postgres/mysql/mariadb), file kredensial sementara |
| `internal/backup/pipeline/pipeline.go` | `Builder.Database`, `Builder.Files`, `Slug`, `ArtifactFileName` |
| `internal/health/check.go` | `Checker.Check`, `Compatible` |
| `internal/health/dsn.go` | `PostgresDSN`, `MySQLDSN`, ping nyata |
| `internal/health/store.go` | simpan/baca/pangkas riwayat `health_checks` |

---

### Task 0: Tipe domain bersama

**Files:**
- Create: `internal/domain/backup.go`

- [ ] **Step 1: Buat file**

`internal/domain/backup.go`:
```go
package domain

type DBType string

const (
	Postgres DBType = "postgres"
	MySQL    DBType = "mysql"
	MariaDB  DBType = "mariadb"
)

func (t DBType) Valid() bool { return t == Postgres || t == MySQL || t == MariaDB }

// DBTarget adalah koneksi database dengan password sudah didekripsi (hanya hidup di memori).
type DBTarget struct {
	Type     DBType
	Host     string
	Port     int
	User     string
	Password string
	Database string
	TLSMode  string // "disable" | "require" | "verify-full"; kosong = disable
	ToolDir  string // folder utilitas native; kosong = cari di PATH
}

type Stage string

const (
	StageNone       Stage = ""
	StageDumping    Stage = "dumping"
	StageArchiving  Stage = "archiving"
	StageValidating Stage = "validating"
	StageUploading  Stage = "uploading"
)

type HealthStatus string

const (
	Healthy   HealthStatus = "healthy"
	Degraded  HealthStatus = "degraded"
	Unhealthy HealthStatus = "unhealthy"
)

type HealthResult struct {
	Status        HealthStatus
	LatencyMS     int64
	ServerVersion string
	ToolVersion   string
	Message       string
}
```

- [ ] **Step 2: Verifikasi kompilasi dan commit**

Run: `go build ./internal/domain/`
Expected: tanpa output.

```bash
git add internal/domain
git commit -m "feat(domain): db target, stage and health types"
```

---

### Task 1: Runner proses tanpa shell

**Files:**
- Create: `internal/backup/process/process.go`
- Test: `internal/backup/process/process_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/backup/process/process_test.go`:
```go
package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess dipanggil sebagai proses anak oleh test lain; bukan test sungguhan.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER") != "1" {
		return
	}
	switch os.Getenv("HELPER_MODE") {
	case "stdout":
		fmt.Fprint(os.Stdout, "hello-dump")
	case "fail":
		fmt.Fprint(os.Stderr, "boom password=hunter2 end")
		os.Exit(3)
	case "sleep":
		time.Sleep(30 * time.Second)
	case "env":
		fmt.Fprint(os.Stdout, os.Getenv("MY_SETTING"))
	case "args":
		for i, a := range os.Args {
			if a == "--" {
				fmt.Fprint(os.Stdout, strings.Join(os.Args[i+1:], "|"))
			}
		}
	}
	os.Exit(0)
}

func helper(mode string, env ...string) Spec {
	return Spec{
		Path: os.Args[0],
		Args: []string{"-test.run=TestHelperProcess"},
		Env:  append([]string{"GO_WANT_HELPER=1", "HELPER_MODE=" + mode}, env...),
	}
}

func TestRunCapturesStdout(t *testing.T) {
	var out bytes.Buffer
	res, err := Run(context.Background(), helper("stdout"), &out)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if out.String() != "hello-dump" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestRunNonZeroExitRedactsStderr(t *testing.T) {
	spec := helper("fail")
	spec.Redact = []string{"hunter2"}
	res, err := Run(context.Background(), spec, nil)
	if err == nil || res.ExitCode != 3 {
		t.Fatalf("want exit 3 error, got res=%+v err=%v", res, err)
	}
	if strings.Contains(res.Stderr, "hunter2") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("secret leaked: stderr=%q err=%v", res.Stderr, err)
	}
	if !strings.Contains(res.Stderr, "boom") {
		t.Fatalf("stderr lost: %q", res.Stderr)
	}
}

func TestRunCancelKillsProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Run(ctx, helper("sleep"), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline exceeded, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("process not killed promptly: %v", time.Since(start))
	}
}

func TestRunPassesEnv(t *testing.T) {
	var out bytes.Buffer
	if _, err := Run(context.Background(), helper("env", "MY_SETTING=abc"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "abc" {
		t.Fatalf("env = %q", out.String())
	}
}

func TestRunDoesNotInvokeShell(t *testing.T) {
	spec := helper("args")
	spec.Args = append(spec.Args, "--", "a; echo pwned", "$HOME", "`id`")
	var out bytes.Buffer
	if _, err := Run(context.Background(), spec, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a; echo pwned|$HOME|`id`" {
		t.Fatalf("args mangled: %q", out.String())
	}
}

func TestRunMissingBinary(t *testing.T) {
	_, err := Run(context.Background(), Spec{Path: "definitely-not-a-real-binary-xyz"}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/backup/process/ -v`
Expected: FAIL (`undefined: Run`)

- [ ] **Step 3: Implementasi**

`internal/backup/process/process.go`:
```go
// Package process menjalankan utilitas eksternal tanpa shell.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxStderr = 64 * 1024

type Spec struct {
	Path   string
	Args   []string
	Env    []string // tambahan, format KEY=VALUE
	Redact []string // string rahasia yang harus disamarkan dari stderr/pesan error
}

type Result struct {
	ExitCode int
	Stderr   string // sudah di-redact
}

type limitedBuffer struct {
	buf []byte
}

// Write menyimpan hanya maxStderr byte pertama tetapi melaporkan panjang penuh agar proses tidak terblokir.
func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxStderr - len(l.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		l.buf = append(l.buf, p[:room]...)
	}
	return len(p), nil
}

func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

// Run menjalankan spec; stdout di-stream ke stdout (nil = dibuang). Context dibatalkan = proses dimatikan.
func Run(ctx context.Context, spec Spec, stdout io.Writer) (Result, error) {
	if stdout == nil {
		stdout = io.Discard
	}
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdout = stdout
	var errBuf limitedBuffer
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 5 * time.Second

	runErr := cmd.Run()
	res := Result{Stderr: strings.TrimSpace(redact(string(errBuf.buf), spec.Redact))}
	if runErr == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	name := filepath.Base(spec.Path)
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		res.ExitCode = ee.ExitCode()
		msg := res.Stderr
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		return res, fmt.Errorf("%s exited with code %d: %s", name, res.ExitCode, msg)
	}
	return res, fmt.Errorf("run %s: %s", name, redact(runErr.Error(), spec.Redact))
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/process/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/backup/process
git commit -m "feat(process): shell-free command runner with redaction and cancellation"
```

---

### Task 2: Utilitas native (nama, resolve, versi)

**Files:**
- Create: `internal/backup/tools/tools.go`
- Test: `internal/backup/tools/tools_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/backup/tools/tools_test.go`:
```go
package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"vaultory/internal/domain"
)

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in           string
		major, minor int
		patch        int
		flavor       Flavor
	}{
		{"pg_dump (PostgreSQL) 16.2", 16, 2, -1, FlavorPostgres},
		{"pg_dump (PostgreSQL) 17.0 (Debian 17.0-1.pgdg120+1)", 17, 0, -1, FlavorPostgres},
		{"mysqldump  Ver 8.0.36 for Linux on x86_64 (MySQL Community Server - GPL)", 8, 0, 36, ""},
		{"mysqldump  Ver 10.19 Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)", 10, 19, -1, FlavorMariaDB},
		{"mariadb-dump from 11.4.2-MariaDB, client 10.19 for Linux (x86_64)", 11, 4, 2, FlavorMariaDB},
		{"16.2 (Debian 16.2-1.pgdg120+2)", 16, 2, -1, ""},
		{"10.11.6-MariaDB-0+deb12u1", 10, 11, 6, FlavorMariaDB},
	}
	for _, c := range cases {
		v, err := ParseVersion(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if v.Major != c.major || v.Minor != c.minor || v.Patch != c.patch || v.Flavor != c.flavor {
			t.Errorf("%q => %+v", c.in, v)
		}
	}
	if _, err := ParseVersion("no version here"); err == nil {
		t.Error("expected error for text without version")
	}
}

func TestVersionString(t *testing.T) {
	if s := (Version{Major: 16, Minor: 2, Patch: -1}).String(); s != "16.2" {
		t.Errorf("got %q", s)
	}
	if s := (Version{Major: 8, Minor: 0, Patch: 36}).String(); s != "8.0.36" {
		t.Errorf("got %q", s)
	}
}

func TestDumpTool(t *testing.T) {
	if DumpTool(domain.Postgres) != "pg_dump" || DumpTool(domain.MySQL) != "mysqldump" || DumpTool(domain.MariaDB) != "mariadb-dump" {
		t.Fatal("wrong tool names")
	}
}

func TestResolveFromDir(t *testing.T) {
	dir := t.TempDir()
	file := "pg_dump"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	full := filepath.Join(dir, file)
	if err := os.WriteFile(full, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(dir, "pg_dump")
	if err != nil || got != full {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := Resolve(dir, "mysqldump"); err == nil {
		t.Fatal("missing tool in dir must error")
	}
	if _, err := Resolve("", "vaultory-no-such-tool-xyz"); err == nil {
		t.Fatal("missing tool in PATH must error")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/backup/tools/ -v`
Expected: FAIL (`undefined: ParseVersion`)

- [ ] **Step 3: Implementasi**

`internal/backup/tools/tools.go`:
```go
// Package tools menemukan dan memeriksa utilitas dump native.
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"vaultory/internal/backup/process"
	"vaultory/internal/domain"
)

type Flavor string

const (
	FlavorPostgres Flavor = "postgres"
	FlavorMySQL    Flavor = "mysql"
	FlavorMariaDB  Flavor = "mariadb"
)

type Version struct {
	Major, Minor int
	Patch        int // -1 bila tidak ada
	Flavor       Flavor
	Raw          string
}

func (v Version) String() string {
	if v.Patch >= 0 {
		return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

var verRe = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// ParseVersion mengambil angka versi pertama pada teks. Flavor hanya diisi bila teks menyebutkannya.
func ParseVersion(s string) (Version, error) {
	m := verRe.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("no version found in %q", strings.TrimSpace(s))
	}
	v := Version{Patch: -1, Raw: strings.TrimSpace(s)}
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		v.Patch, _ = strconv.Atoi(m[3])
	}
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "mariadb"):
		v.Flavor = FlavorMariaDB
	case strings.Contains(lower, "postgresql"):
		v.Flavor = FlavorPostgres
	}
	return v, nil
}

func DumpTool(t domain.DBType) string {
	switch t {
	case domain.Postgres:
		return "pg_dump"
	case domain.MySQL:
		return "mysqldump"
	case domain.MariaDB:
		return "mariadb-dump"
	}
	return ""
}

// Resolve mencari executable di dir (bila diisi) atau di PATH.
func Resolve(dir, name string) (string, error) {
	if dir == "" {
		p, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("%s not found in PATH", name)
		}
		return p, nil
	}
	candidates := []string{name}
	if runtime.GOOS == "windows" {
		candidates = []string{name + ".exe", name}
	}
	for _, c := range candidates {
		p := filepath.Join(dir, c)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("%s not found in %s", name, dir)
}

// DetectVersion menjalankan `<tool> --version` dan mem-parse hasilnya.
func DetectVersion(ctx context.Context, path string) (Version, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	if _, err := process.Run(ctx, process.Spec{Path: path, Args: []string{"--version"}}, &out); err != nil {
		return Version{}, err
	}
	return ParseVersion(out.String())
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/tools/ -v`
Expected: PASS. (`DetectVersion` dicakup oleh smoke test Task 6 Step 6 dengan utilitas sungguhan bila terpasang.)

- [ ] **Step 5: Commit**

```bash
git add internal/backup/tools
git commit -m "feat(tools): resolve dump utilities and parse versions"
```

---

### Task 3: ZIP streaming, validasi, dan checksum

**Files:**
- Create: `internal/backup/archive/zip.go`
- Test: `internal/backup/archive/zip_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/backup/archive/zip_test.go`:
```go
package archive

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readZip(t *testing.T, path string) map[string]string {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	out := map[string]string{}
	for _, f := range r.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestWriteStreamAndFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "note.txt")
	os.WriteFile(src, []byte("file-content"), 0o644)
	info, _ := os.Stat(src)

	final := filepath.Join(dir, "out", "a.zip")
	w, err := Create(final, 6)
	if err != nil {
		t.Fatal(err)
	}
	ew, err := w.NewEntry("db.sql")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(ew, "SELECT 1;")
	if ew.N() != 9 {
		t.Fatalf("N = %d", ew.N())
	}
	if err := w.AddFile("1-docs/note.txt", src, info); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final); err == nil {
		t.Fatal("final file must not exist before Close")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final + ".partial"); err == nil {
		t.Fatal("partial file must be gone after Close")
	}
	got := readZip(t, final)
	if got["db.sql"] != "SELECT 1;" || got["1-docs/note.txt"] != "file-content" {
		t.Fatalf("zip content wrong: %v", got)
	}
	if w.Files() != 2 || w.Bytes() != 9+12 {
		t.Fatalf("counters files=%d bytes=%d", w.Files(), w.Bytes())
	}
}

func TestLevelZeroUsesStore(t *testing.T) {
	final := filepath.Join(t.TempDir(), "s.zip")
	w, _ := Create(final, 0)
	ew, _ := w.NewEntry("x")
	io.WriteString(ew, strings.Repeat("a", 1000))
	w.Close()
	r, _ := zip.OpenReader(final)
	defer r.Close()
	if r.File[0].Method != zip.Store {
		t.Fatalf("method = %d, want Store", r.File[0].Method)
	}
}

func TestLevelValidation(t *testing.T) {
	if _, err := Create(filepath.Join(t.TempDir(), "x.zip"), 10); err == nil {
		t.Fatal("level 10 must be rejected")
	}
}

func TestUnsafeNamesRejected(t *testing.T) {
	w, _ := Create(filepath.Join(t.TempDir(), "x.zip"), 6)
	defer w.Abort()
	for _, bad := range []string{"", "../evil", "a/../../evil", "/abs", `a\b`, "C:/x", "a//b"} {
		if _, err := w.NewEntry(bad); err == nil {
			t.Errorf("name %q must be rejected", bad)
		}
	}
	for _, good := range []string{"ok/name.txt", "dir/file:1.txt", "1-docs/a b.txt"} {
		if _, err := w.NewEntry(good); err != nil {
			t.Errorf("valid name %q rejected: %v", good, err)
		}
	}
	if _, err := w.NewEntry(".."); !errors.Is(err, ErrUnsafeName) {
		t.Errorf("want ErrUnsafeName, got %v", err)
	}
}

func TestAbortRemovesPartial(t *testing.T) {
	final := filepath.Join(t.TempDir(), "x.zip")
	w, _ := Create(final, 6)
	w.NewEntry("a")
	w.Abort()
	if _, err := os.Stat(final + ".partial"); err == nil {
		t.Fatal("partial must be removed")
	}
	if _, err := os.Stat(final); err == nil {
		t.Fatal("final must not exist")
	}
	w.Abort() // idempoten
}

func TestValidate(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.zip")
	w, _ := Create(good, 6)
	ew, _ := w.NewEntry("a.txt")
	io.WriteString(ew, "x")
	w.Close()
	n, err := Validate(good)
	if err != nil || n != 1 {
		t.Fatalf("validate good: n=%d err=%v", n, err)
	}

	empty := filepath.Join(dir, "empty.zip")
	w2, _ := Create(empty, 6)
	w2.Close()
	if _, err := Validate(empty); err == nil {
		t.Error("empty zip must be invalid")
	}

	notzip := filepath.Join(dir, "no.zip")
	os.WriteFile(notzip, []byte("not a zip"), 0o644)
	if _, err := Validate(notzip); err == nil {
		t.Error("garbage must be invalid")
	}
}

func TestSHA256File(t *testing.T) {
	p := filepath.Join(t.TempDir(), "abc")
	os.WriteFile(p, []byte("abc"), 0o644)
	sum, size, err := SHA256File(p)
	if err != nil || size != 3 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	if sum != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sum = %s", sum)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/backup/archive/ -v`
Expected: FAIL (`undefined: Create`)

- [ ] **Step 3: Implementasi**

`internal/backup/archive/zip.go`:
```go
// Package archive menulis artifact ZIP secara streaming.
package archive

import (
	"archive/zip"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

type Writer struct {
	final, partial string
	f              *os.File
	zw             *zip.Writer
	method         uint16
	files, bytes   int64
	done           bool
}

// Create membuat <path>.partial; file final baru muncul setelah Close berhasil.
// level 0 = Store (tanpa kompresi), 1..9 = Deflate.
func Create(finalPath string, level int) (*Writer, error) {
	if level < 0 || level > 9 {
		return nil, fmt.Errorf("zip level must be between 0 and 9, got %d", level)
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
		return nil, err
	}
	partial := finalPath + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	zw := zip.NewWriter(f)
	w := &Writer{final: finalPath, partial: partial, f: f, zw: zw, method: zip.Store}
	if level > 0 {
		w.method = zip.Deflate
		zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(out, level)
		})
	}
	return w, nil
}

// ErrUnsafeName dikembalikan untuk nama entry yang tidak aman (traversal, absolut, backslash, drive letter).
var ErrUnsafeName = errors.New("unsafe archive entry name")

func hasDriveLetter(name string) bool {
	if len(name) < 2 || name[1] != ':' {
		return false
	}
	c := name[0] | 0x20
	return c >= 'a' && c <= 'z'
}

// validateName: ':' di tengah nama diperbolehkan (valid di Linux); drive letter di awal ditolak.
func validateName(name string) error {
	clean := path.Clean(name)
	if name == "" || clean != name || clean == "." || clean == ".." ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") ||
		strings.Contains(name, `\`) || hasDriveLetter(name) {
		return fmt.Errorf("%w %q", ErrUnsafeName, name)
	}
	return nil
}

type EntryWriter struct {
	parent *Writer
	w      io.Writer
	n      int64
}

func (e *EntryWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	e.n += int64(n)
	e.parent.bytes += int64(n)
	return n, err
}

// N jumlah byte yang sudah ditulis ke entry ini (sebelum kompresi).
func (e *EntryWriter) N() int64 { return e.n }

// NewEntry membuka entry baru; tulis isinya lewat EntryWriter. Entry sebelumnya otomatis ditutup.
func (w *Writer) NewEntry(name string) (*EntryWriter, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	hdr := &zip.FileHeader{Name: name, Method: w.method, Modified: time.Now()}
	hdr.SetMode(0o600)
	zw, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return nil, err
	}
	w.files++
	return &EntryWriter{parent: w, w: zw}, nil
}

// AddFile menyalin file dari disk (streaming) dengan mode dan mtime aslinya.
func (w *Writer) AddFile(name, srcPath string, info fs.FileInfo) error {
	if err := validateName(name); err != nil {
		return err
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = name
	hdr.Method = w.method
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	zw, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	w.files++
	n, err := io.Copy(zw, src)
	w.bytes += n
	return err
}

func (w *Writer) Files() int64 { return w.files }
func (w *Writer) Bytes() int64 { return w.bytes }

// Close menyelesaikan ZIP lalu me-rename .partial menjadi file final.
func (w *Writer) Close() error {
	if w.done {
		return nil
	}
	w.done = true
	if err := w.zw.Close(); err != nil {
		w.f.Close()
		os.Remove(w.partial)
		return err
	}
	if err := w.f.Sync(); err != nil {
		w.f.Close()
		os.Remove(w.partial)
		return err
	}
	if err := w.f.Close(); err != nil {
		os.Remove(w.partial)
		return err
	}
	return os.Rename(w.partial, w.final)
}

// Abort membuang hasil parsial. Aman dipanggil berulang.
func (w *Writer) Abort() {
	if w.done {
		return
	}
	w.done = true
	w.zw.Close()
	w.f.Close()
	os.Remove(w.partial)
}

// Validate memastikan ZIP bisa dibuka, tidak kosong, dan semua nama entry aman. Mengembalikan jumlah entry.
func Validate(zipPath string) (int, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, fmt.Errorf("artifact is not a readable zip: %w", err)
	}
	defer r.Close()
	if len(r.File) == 0 {
		return 0, errors.New("artifact zip has no entries")
	}
	for _, f := range r.File {
		if err := validateName(f.Name); err != nil {
			return 0, err
		}
	}
	return len(r.File), nil
}

func SHA256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/archive/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/backup/archive
git commit -m "feat(archive): streaming zip writer, validation, sha256"
```

---

### Task 4: Konfigurasi, aturan, dan walker file

**Files:**
- Create: `internal/backup/files/config.go`, `internal/backup/files/rules.go`, `internal/backup/files/walk.go`
- Test: `internal/backup/files/config_test.go`, `internal/backup/files/rules_test.go`, `internal/backup/files/walk_test.go`

- [ ] **Step 1: Test config (gagal dulu)**

`internal/backup/files/config_test.go`:
```go
package files

import (
	"path/filepath"
	"testing"
)

func TestParseConfigDefaults(t *testing.T) {
	root := t.TempDir()
	raw := `{"paths":[` + jsonString(root) + `]}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IncludeHidden || cfg.Symlinks != SymlinkSkip || cfg.FailOnReadError {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

func TestParseConfigOverrides(t *testing.T) {
	root := t.TempDir()
	raw := `{"paths":[` + jsonString(root) + `],"include_hidden":false,"symlinks":"follow","exclude":["*.tmp"],"fail_on_read_error":true}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IncludeHidden || cfg.Symlinks != SymlinkFollow || !cfg.FailOnReadError || len(cfg.Exclude) != 1 {
		t.Fatalf("overrides wrong: %+v", cfg)
	}
}

func TestParseConfigInvalid(t *testing.T) {
	bad := []string{
		`{}`,
		`{"paths":[]}`,
		`{"paths":["relative/dir"]}`,
		`{"paths":["` + "/" + `"],"symlinks":"preserve"}`,
		`{"paths":["/"],"unknown":1}`,
		`not json`,
	}
	for _, raw := range bad {
		if _, err := ParseConfig(raw); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func jsonString(p string) string {
	// escape backslash untuk path Windows
	out := `"`
	for _, r := range filepath.ToSlash(p) {
		out += string(r)
	}
	return out + `"`
}
```
Catatan: `filepath.ToSlash` membuat path Windows (`C:/Users/...`) valid sebagai JSON dan tetap absolut bagi `filepath.IsAbs`.

- [ ] **Step 2: Test rules (gagal dulu)**

`internal/backup/files/rules_test.go`:
```go
package files

import "testing"

func TestExcluded(t *testing.T) {
	r := Rules{Exclude: []string{".git/", "node_modules/", "*.tmp", "build/out.bin"}}
	cases := []struct {
		rel   string
		isDir bool
		want  bool
	}{
		{".git", true, true},
		{"src/.git", true, true},
		{".git", false, false}, // file bernama .git tidak terkena pola direktori
		{"node_modules", true, true},
		{"a/b.tmp", false, true},
		{"a/b.go", false, false},
		{"vendor", true, false},
		{"build/out.bin", false, true},
		{"x/build/out.bin", false, false}, // pola ber-slash dicocokkan ke path relatif penuh
	}
	for _, c := range cases {
		if got := r.Excluded(c.rel, c.isDir); got != c.want {
			t.Errorf("Excluded(%q, dir=%v) = %v, want %v", c.rel, c.isDir, got, c.want)
		}
	}
}

func TestIncludeFile(t *testing.T) {
	r := Rules{Include: []string{"*.go", "docs/"}}
	cases := map[string]bool{
		"main.go":          true,
		"pkg/x.go":         true,
		"docs/readme.txt":  true,
		"docs/a/b.txt":     true,
		"other/x.txt":      false,
		"readme.md":        false,
	}
	for rel, want := range cases {
		if got := r.IncludeFile(rel); got != want {
			t.Errorf("IncludeFile(%q) = %v, want %v", rel, got, want)
		}
	}
	if !(Rules{}).IncludeFile("anything") {
		t.Error("empty include must include everything")
	}
}
```

- [ ] **Step 3: Test walker (gagal dulu)**

`internal/backup/files/walk_test.go`:
```go
package files

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T) string {
	root := t.TempDir()
	for _, f := range []string{"a.txt", "b.tmp", ".hidden", "src/main.go", "src/.env", ".git/config", "node_modules/x/index.js"} {
		write(t, root, f, "x")
	}
	return root
}

func collect(t *testing.T, root string, cfg Config, rules Rules) ([]string, []Skip) {
	t.Helper()
	var got []string
	skipped, err := Walk(root, cfg, rules, func(e Entry) error {
		got = append(got, e.Rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	return got, skipped
}

func baseCfg() Config { return Config{IncludeHidden: true, Symlinks: SymlinkSkip} }

func TestWalkExcludes(t *testing.T) {
	got, _ := collect(t, tree(t), baseCfg(), Rules{Exclude: []string{".git/", "node_modules/", "*.tmp"}})
	want := []string{".hidden", "a.txt", "src/.env", "src/main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWalkHiddenOff(t *testing.T) {
	cfg := baseCfg()
	cfg.IncludeHidden = false
	got, _ := collect(t, tree(t), cfg, Rules{Exclude: []string{"node_modules/", "*.tmp"}})
	want := []string{"a.txt", "src/main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWalkInclude(t *testing.T) {
	got, _ := collect(t, tree(t), baseCfg(), Rules{Include: []string{"*.go"}, Exclude: []string{".git/", "node_modules/"}})
	if !reflect.DeepEqual(got, []string{"src/main.go"}) {
		t.Fatalf("got %v", got)
	}
}

func TestWalkSingleFileRoot(t *testing.T) {
	root := tree(t)
	got, _ := collect(t, filepath.Join(root, "a.txt"), baseCfg(), Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("got %v", got)
	}
}

func TestWalkMissingRootIsError(t *testing.T) {
	_, err := Walk(filepath.Join(t.TempDir(), "nope"), baseCfg(), Rules{}, func(Entry) error { return nil })
	if err == nil {
		t.Fatal("missing root must be an error")
	}
}

func TestWalkSymlinkPolicies(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "x")
	if err := os.Symlink(filepath.Join(root, "a.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	os.MkdirAll(filepath.Join(root, "d"), 0o755)
	os.Symlink(filepath.Join(root, "d"), filepath.Join(root, "dlink"))

	got, skipped := collect(t, root, baseCfg(), Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("skip policy got %v", got)
	}
	if len(skipped) != 2 {
		t.Fatalf("expected 2 skipped symlinks, got %v", skipped)
	}

	cfg := baseCfg()
	cfg.Symlinks = SymlinkFollow
	got, skipped = collect(t, root, cfg, Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt", "link.txt"}) {
		t.Fatalf("follow policy got %v", got)
	}
	if len(skipped) != 1 { // symlink ke direktori tetap dilewati
		t.Fatalf("expected dir symlink skipped, got %v", skipped)
	}
}
```

- [ ] **Step 4: Jalankan semua, pastikan gagal**

Run: `go test ./internal/backup/files/ -v`
Expected: FAIL (`undefined: ParseConfig`)

- [ ] **Step 5: Implementasi config**

`internal/backup/files/config.go`:
```go
// Package files menelusuri sumber file/folder dengan aturan include/exclude.
package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
)

type SymlinkPolicy string

const (
	SymlinkSkip   SymlinkPolicy = "skip"
	SymlinkFollow SymlinkPolicy = "follow" // hanya symlink ke file; symlink ke direktori dilewati
)

type Config struct {
	Paths           []string      `json:"paths"`
	Include         []string      `json:"include"`
	Exclude         []string      `json:"exclude"`
	IncludeHidden   bool          `json:"include_hidden"`
	Symlinks        SymlinkPolicy `json:"symlinks"`
	FailOnReadError bool          `json:"fail_on_read_error"`
}

func (c Config) Rules() Rules { return Rules{Include: c.Include, Exclude: c.Exclude} }

// ParseConfig mem-parse files_config_json dengan default: include_hidden=true, symlinks=skip.
func ParseConfig(raw string) (Config, error) {
	cfg := Config{IncludeHidden: true, Symlinks: SymlinkSkip}
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid files config: %w", err)
	}
	if len(cfg.Paths) == 0 {
		return Config{}, errors.New("files config: at least one path is required")
	}
	for _, p := range cfg.Paths {
		if !filepath.IsAbs(p) {
			return Config{}, fmt.Errorf("files config: path %q must be absolute", p)
		}
	}
	switch cfg.Symlinks {
	case SymlinkSkip, SymlinkFollow:
	case "":
		cfg.Symlinks = SymlinkSkip
	default:
		return Config{}, fmt.Errorf("files config: symlinks must be %q or %q", SymlinkSkip, SymlinkFollow)
	}
	return cfg, nil
}
```

- [ ] **Step 6: Implementasi rules**

`internal/backup/files/rules.go`:
```go
package files

import (
	"path"
	"strings"
)

// Rules: semua path berupa path relatif dengan pemisah "/".
//
// Pola:
//   - berakhiran "/"  : hanya cocok untuk direktori (nama direktori di kedalaman mana pun, atau path relatif bila mengandung "/").
//   - mengandung "/"  : dicocokkan ke path relatif penuh (path.Match; "*" tidak melintasi "/").
//   - selain itu      : dicocokkan ke nama file/direktori saja.
type Rules struct {
	Include []string
	Exclude []string
}

func matchName(pattern, rel string) bool {
	if strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, rel)
		return ok
	}
	ok, _ := path.Match(pattern, path.Base(rel))
	return ok
}

func (r Rules) Excluded(rel string, isDir bool) bool {
	for _, p := range r.Exclude {
		if strings.HasSuffix(p, "/") {
			if isDir && matchName(strings.TrimSuffix(p, "/"), rel) {
				return true
			}
			continue
		}
		if matchName(p, rel) {
			return true
		}
	}
	return false
}

// IncludeFile: include kosong = semua file. Pola "dir/" meloloskan semua file di bawah direktori itu.
func (r Rules) IncludeFile(rel string) bool {
	if len(r.Include) == 0 {
		return true
	}
	for _, p := range r.Include {
		if strings.HasSuffix(p, "/") {
			d := strings.TrimSuffix(p, "/")
			for dir := path.Dir(rel); dir != "." && dir != "/"; dir = path.Dir(dir) {
				if matchName(d, dir) {
					return true
				}
			}
			continue
		}
		if matchName(p, rel) {
			return true
		}
	}
	return false
}
```

- [ ] **Step 7: Implementasi walker**

`internal/backup/files/walk.go`:
```go
package files

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Entry struct {
	Rel  string // relatif terhadap root, pemisah "/"
	Abs  string
	Info fs.FileInfo
}

type Skip struct {
	Path   string
	Reason string
}

// Walk memanggil onFile untuk setiap file yang lolos aturan. Kesalahan baca pada item dicatat sebagai Skip
// (atau menggagalkan Walk bila cfg.FailOnReadError). Root yang tidak ada selalu error.
func Walk(root string, cfg Config, rules Rules, onFile func(Entry) error) ([]Skip, error) {
	var skipped []Skip
	skip := func(p, reason string) { skipped = append(skipped, Skip{Path: p, Reason: reason}) }

	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(rootReal)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() { // root berupa satu file
		return nil, onFile(Entry{Rel: filepath.Base(rootReal), Abs: rootReal, Info: st})
	}

	err = filepath.WalkDir(rootReal, func(abs string, d fs.DirEntry, werr error) error {
		rel, rerr := filepath.Rel(rootReal, abs)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if werr != nil {
			if rel == "." || cfg.FailOnReadError {
				return werr
			}
			skip(abs, werr.Error())
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "." {
			return nil
		}
		if !cfg.IncludeHidden && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 {
			if cfg.Symlinks != SymlinkFollow {
				skip(abs, "symlink skipped by policy")
				return nil
			}
			info, serr := os.Stat(abs)
			if serr != nil {
				if cfg.FailOnReadError {
					return serr
				}
				skip(abs, serr.Error())
				return nil
			}
			if !info.Mode().IsRegular() {
				skip(abs, "symlink target is not a regular file")
				return nil
			}
			if rules.Excluded(rel, false) || !rules.IncludeFile(rel) {
				return nil
			}
			return onFile(Entry{Rel: rel, Abs: abs, Info: info})
		}

		if d.IsDir() {
			if rules.Excluded(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			skip(abs, "not a regular file")
			return nil
		}
		if rules.Excluded(rel, false) || !rules.IncludeFile(rel) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			if cfg.FailOnReadError {
				return ierr
			}
			skip(abs, ierr.Error())
			return nil
		}
		return onFile(Entry{Rel: rel, Abs: abs, Info: info})
	})
	return skipped, err
}
```

- [ ] **Step 8: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/files/ -v`
Expected: PASS (`TestWalkSymlinkPolicies` boleh SKIP di Windows tanpa hak symlink; jalankan juga di Linux/CI).

- [ ] **Step 9: Commit**

```bash
git add internal/backup/files
git commit -m "feat(files): config parsing, include/exclude rules, directory walker"
```

---

### Task 5: Builder perintah dump (postgres, mysql, mariadb)

**Files:**
- Create: `internal/backup/dump/dump.go`
- Test: `internal/backup/dump/dump_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/backup/dump/dump_test.go`:
```go
package dump

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"vaultory/internal/domain"
)

func target(t domain.DBType) domain.DBTarget {
	return domain.DBTarget{Type: t, Host: "db.local", Port: 5432, User: "backup", Password: "s3cret", Database: "appdb"}
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return strings.TrimPrefix(e, key+"=")
		}
	}
	return ""
}

func TestPostgresPlan(t *testing.T) {
	plan, err := Build(target(domain.Postgres), "/usr/bin/pg_dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-h", "db.local", "-p", "5432", "-U", "backup", "-d", "appdb", "-Fc", "--no-password"}
	if strings.Join(plan.Spec.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v", plan.Spec.Args)
	}
	if plan.Spec.Path != "/usr/bin/pg_dump" || plan.EntryName != "appdb.dump" {
		t.Fatalf("path/entry wrong: %s %s", plan.Spec.Path, plan.EntryName)
	}
	for _, a := range plan.Spec.Args {
		if strings.Contains(a, "s3cret") {
			t.Fatal("password must never appear in args")
		}
	}
	passfile := envValue(plan.Spec.Env, "PGPASSFILE")
	data, err := os.ReadFile(passfile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "db.local:5432:appdb:backup:s3cret\n" {
		t.Fatalf("pgpass content = %q", data)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(passfile); st.Mode().Perm() != 0o600 {
			t.Fatalf("pgpass perms = %v", st.Mode().Perm())
		}
	}
	if envValue(plan.Spec.Env, "PGSSLMODE") != "disable" {
		t.Fatalf("sslmode = %q", envValue(plan.Spec.Env, "PGSSLMODE"))
	}
	if len(plan.Spec.Redact) != 1 || plan.Spec.Redact[0] != "s3cret" {
		t.Fatalf("redact = %v", plan.Spec.Redact)
	}
	plan.Cleanup()
	if _, err := os.Stat(passfile); err == nil {
		t.Fatal("cleanup must remove the credential file")
	}
}

func TestPostgresPassfileEscaping(t *testing.T) {
	tg := target(domain.Postgres)
	tg.Password = `a:b\c`
	plan, err := Build(tg, "pg_dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	data, _ := os.ReadFile(envValue(plan.Spec.Env, "PGPASSFILE"))
	if string(data) != `db.local:5432:appdb:backup:a\:b\\c`+"\n" {
		t.Fatalf("escaping wrong: %q", data)
	}
}

func TestPostgresTLSModes(t *testing.T) {
	for in, want := range map[string]string{"": "disable", "disable": "disable", "require": "require", "verify-full": "verify-full"} {
		tg := target(domain.Postgres)
		tg.TLSMode = in
		plan, err := Build(tg, "pg_dump", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got := envValue(plan.Spec.Env, "PGSSLMODE"); got != want {
			t.Errorf("tls %q => %q, want %q", in, got, want)
		}
		plan.Cleanup()
	}
}

func TestMySQLPlan(t *testing.T) {
	tg := target(domain.MySQL)
	tg.Port = 3306
	plan, err := Build(tg, "/usr/bin/mysqldump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	args := plan.Spec.Args
	if !strings.HasPrefix(args[0], "--defaults-extra-file=") {
		t.Fatalf("defaults-extra-file must be first arg: %v", args)
	}
	for _, must := range []string{"--host=db.local", "--port=3306", "--user=backup", "--ssl-mode=DISABLED",
		"--single-transaction", "--routines", "--triggers", "--events"} {
		if !contains(args, must) {
			t.Errorf("missing arg %s in %v", must, args)
		}
	}
	if args[len(args)-1] != "appdb" {
		t.Fatalf("database must be last arg: %v", args)
	}
	for _, a := range args {
		if strings.Contains(a, "s3cret") {
			t.Fatal("password in args")
		}
	}
	file := strings.TrimPrefix(args[0], "--defaults-extra-file=")
	data, _ := os.ReadFile(file)
	if string(data) != "[client]\npassword=\"s3cret\"\n" {
		t.Fatalf("option file = %q", data)
	}
	if plan.EntryName != "appdb.sql" {
		t.Fatalf("entry = %s", plan.EntryName)
	}
}

func TestMariaDBPlanTLS(t *testing.T) {
	tg := target(domain.MariaDB)
	tg.Port = 3306
	tg.TLSMode = "verify-full"
	plan, err := Build(tg, "/usr/bin/mariadb-dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if !contains(plan.Spec.Args, "--ssl") || !contains(plan.Spec.Args, "--ssl-verify-server-cert") {
		t.Fatalf("verify-full flags missing: %v", plan.Spec.Args)
	}
	tg.TLSMode = "disable"
	plan2, _ := Build(tg, "mariadb-dump", t.TempDir())
	defer plan2.Cleanup()
	if !contains(plan2.Spec.Args, "--skip-ssl") {
		t.Fatalf("disable must use --skip-ssl: %v", plan2.Spec.Args)
	}
}

func TestMySQLOptionFileEscaping(t *testing.T) {
	tg := target(domain.MySQL)
	tg.Port = 3306
	tg.Password = `pa"ss\w`
	plan, err := Build(tg, "mysqldump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	file := strings.TrimPrefix(plan.Spec.Args[0], "--defaults-extra-file=")
	data, _ := os.ReadFile(file)
	if string(data) != "[client]\npassword=\"pa\\\"ss\\\\w\"\n" {
		t.Fatalf("escaping wrong: %q", data)
	}
}

func TestValidationRejectsUnsafeValues(t *testing.T) {
	mut := []func(*domain.DBTarget){
		func(d *domain.DBTarget) { d.Host = "" },
		func(d *domain.DBTarget) { d.Host = "-evil" },
		func(d *domain.DBTarget) { d.User = "--user" },
		func(d *domain.DBTarget) { d.Database = "-x" },
		func(d *domain.DBTarget) { d.Database = "" },
		func(d *domain.DBTarget) { d.Port = 0 },
		func(d *domain.DBTarget) { d.Port = 70000 },
		func(d *domain.DBTarget) { d.Password = "line1\nline2" },
		func(d *domain.DBTarget) { d.TLSMode = "bogus" },
		func(d *domain.DBTarget) { d.Type = "oracle" },
	}
	for i, m := range mut {
		tg := target(domain.Postgres)
		m(&tg)
		if _, err := Build(tg, "pg_dump", t.TempDir()); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/backup/dump/ -v`
Expected: FAIL (`undefined: Build`)

- [ ] **Step 3: Implementasi**

`internal/backup/dump/dump.go`:
```go
// Package dump membangun spesifikasi proses untuk utilitas dump native. Paket ini tidak menjalankan apa pun.
package dump

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"vaultory/internal/backup/process"
	"vaultory/internal/domain"
)

type Plan struct {
	Spec      process.Spec
	EntryName string // nama entry di dalam ZIP
	Cleanup   func() // menghapus file kredensial sementara; selalu non-nil
}

// Build memvalidasi target lalu membuat Plan. toolPath adalah executable yang sudah di-resolve;
// tmpDir adalah folder untuk file kredensial sementara ("" = default OS).
func Build(t domain.DBTarget, toolPath, tmpDir string) (Plan, error) {
	if err := validate(&t); err != nil {
		return Plan{}, err
	}
	switch t.Type {
	case domain.Postgres:
		return buildPostgres(t, toolPath, tmpDir)
	case domain.MySQL:
		return buildMySQL(t, toolPath, tmpDir, false)
	case domain.MariaDB:
		return buildMySQL(t, toolPath, tmpDir, true)
	}
	return Plan{}, fmt.Errorf("unsupported database type %q", t.Type)
}

func validate(t *domain.DBTarget) error {
	if !t.Type.Valid() {
		return fmt.Errorf("unsupported database type %q", t.Type)
	}
	for name, v := range map[string]string{"host": t.Host, "user": t.User, "database": t.Database} {
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
		if strings.HasPrefix(v, "-") {
			return fmt.Errorf("%s must not start with '-'", name)
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("%s contains invalid characters", name)
		}
	}
	if strings.ContainsAny(t.Password, "\x00\r\n") {
		return errors.New("password contains characters that cannot be passed safely (NUL or newline)")
	}
	if t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("port %d out of range", t.Port)
	}
	switch t.TLSMode {
	case "":
		t.TLSMode = "disable"
	case "disable", "require", "verify-full":
	default:
		return fmt.Errorf("unknown tls mode %q", t.TLSMode)
	}
	return nil
}

func writeSecretFile(dir, pattern, content string) (string, func(), error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", nil, fmt.Errorf("create credential file: %w", err)
	}
	name := f.Name()
	cleanup := func() { os.Remove(name) }
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		cleanup()
		return "", nil, err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return name, cleanup, nil
}

func escapePgpass(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `:`, `\:`)
}

func buildPostgres(t domain.DBTarget, toolPath, tmpDir string) (Plan, error) {
	line := strings.Join([]string{escapePgpass(t.Host), strconv.Itoa(t.Port), escapePgpass(t.Database),
		escapePgpass(t.User), escapePgpass(t.Password)}, ":") + "\n"
	file, cleanup, err := writeSecretFile(tmpDir, "vaultory-pgpass-*", line)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Spec: process.Spec{
			Path: toolPath,
			Args: []string{"-h", t.Host, "-p", strconv.Itoa(t.Port), "-U", t.User, "-d", t.Database, "-Fc", "--no-password"},
			Env: []string{
				"PGPASSFILE=" + file,
				"PGSSLMODE=" + t.TLSMode,
				"PGCONNECT_TIMEOUT=15",
			},
			Redact: []string{t.Password},
		},
		EntryName: t.Database + ".dump",
		Cleanup:   cleanup,
	}, nil
}

func escapeOptValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func buildMySQL(t domain.DBTarget, toolPath, tmpDir string, mariadb bool) (Plan, error) {
	file, cleanup, err := writeSecretFile(tmpDir, "vaultory-mycnf-*", "[client]\npassword=\""+escapeOptValue(t.Password)+"\"\n")
	if err != nil {
		return Plan{}, err
	}
	args := []string{
		"--defaults-extra-file=" + file, // harus argumen pertama
		"--host=" + t.Host,
		"--port=" + strconv.Itoa(t.Port),
		"--user=" + t.User,
	}
	args = append(args, tlsArgs(t.TLSMode, mariadb)...)
	args = append(args, "--single-transaction", "--routines", "--triggers", "--events", t.Database)
	return Plan{
		Spec:      process.Spec{Path: toolPath, Args: args, Redact: []string{t.Password}},
		EntryName: t.Database + ".sql",
		Cleanup:   cleanup,
	}, nil
}

func tlsArgs(mode string, mariadb bool) []string {
	if mariadb {
		switch mode {
		case "require":
			return []string{"--ssl"}
		case "verify-full":
			return []string{"--ssl", "--ssl-verify-server-cert"}
		}
		return []string{"--skip-ssl"}
	}
	switch mode {
	case "require":
		return []string{"--ssl-mode=REQUIRED"}
	case "verify-full":
		return []string{"--ssl-mode=VERIFY_IDENTITY"}
	}
	return []string{"--ssl-mode=DISABLED"}
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/dump/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/backup/dump
git commit -m "feat(dump): build pg_dump/mysqldump/mariadb-dump commands with temp credential files"
```

---

### Task 6: Pipeline pembuat artifact

**Files:**
- Create: `internal/backup/pipeline/pipeline.go`
- Test: `internal/backup/pipeline/pipeline_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/backup/pipeline/pipeline_test.go`:
```go
package pipeline

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vaultory/internal/backup/archive"
	"vaultory/internal/backup/files"
	"vaultory/internal/backup/process"
	"vaultory/internal/domain"
)

var fixedTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func TestSlugAndFileName(t *testing.T) {
	cases := map[string]string{
		"Production PostgreSQL": "production-postgresql",
		"  DB__A / main ":       "db-a-main",
		"!!!":                   "backup",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ArtifactFileName("DB A", fixedTime); got != "db-a-20260304-050607.zip" {
		t.Errorf("file name = %q", got)
	}
}

type fakes struct {
	out     string
	runErr  error
	stages  []domain.Stage
	logs    []string
	spec    process.Spec
	resolve string
}

func (f *fakes) builder(staging string) *Builder {
	b := NewBuilder(Deps{
		Resolve: func(dir, name string) (string, error) {
			if f.resolve != "" {
				return "", errors.New(f.resolve)
			}
			return "/fake/" + name, nil
		},
		Run: func(ctx context.Context, spec process.Spec, stdout io.Writer) (process.Result, error) {
			f.spec = spec
			io.WriteString(stdout, f.out)
			return process.Result{}, f.runErr
		},
	}, staging, "")
	b.Now = func() time.Time { return fixedTime }
	b.OnStage = func(s domain.Stage) { f.stages = append(f.stages, s) }
	b.Log = func(level string, stage domain.Stage, msg string) { f.logs = append(f.logs, level+": "+msg) }
	return b
}

func dbJob() DBJob {
	return DBJob{
		ExecutionID: "exec-1", Name: "DB A", ZipLevel: 6,
		Target: domain.DBTarget{Type: domain.Postgres, Host: "h", Port: 5432, User: "u", Password: "pw", Database: "appdb"},
	}
}

func zipEntries(t *testing.T, p string) map[string]string {
	t.Helper()
	r, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	m := map[string]string{}
	for _, f := range r.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		m[f.Name] = string(b)
	}
	return m
}

func TestDatabaseBuildsZipWithDump(t *testing.T) {
	staging := t.TempDir()
	f := &fakes{out: "PGDMP-binary-data"}
	res, err := f.builder(staging).Database(context.Background(), dbJob())
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(staging, "exec-1", "db-a-20260304-050607.zip")
	if res.Path != wantPath || res.FileName != "db-a-20260304-050607.zip" {
		t.Fatalf("path = %s", res.Path)
	}
	if got := zipEntries(t, res.Path); got["appdb.dump"] != "PGDMP-binary-data" || len(got) != 1 {
		t.Fatalf("zip entries = %v", got)
	}
	sum, size, _ := archive.SHA256File(res.Path)
	if res.SHA256 != sum || res.Size != size || res.Entries != 1 {
		t.Fatalf("result mismatch: %+v (sum %s size %d)", res, sum, size)
	}
	if len(f.stages) == 0 || f.stages[0] != domain.StageDumping || f.stages[len(f.stages)-1] != domain.StageValidating {
		t.Fatalf("stages = %v", f.stages)
	}
	if f.spec.Path != "/fake/pg_dump" {
		t.Fatalf("tool path = %s", f.spec.Path)
	}
	if entries, _ := os.ReadDir(filepath.Join(staging, "exec-1")); len(entries) != 1 {
		t.Fatalf("staging should contain only the zip, got %v", entries)
	}
}

func TestDatabaseFailureLeavesNoArtifact(t *testing.T) {
	staging := t.TempDir()
	f := &fakes{out: "partial", runErr: errors.New("pg_dump exited with code 1")}
	if _, err := f.builder(staging).Database(context.Background(), dbJob()); err == nil {
		t.Fatal("expected error")
	}
	entries, _ := os.ReadDir(filepath.Join(staging, "exec-1"))
	if len(entries) != 0 {
		t.Fatalf("no files should remain, got %v", entries)
	}
}

func TestDatabaseEmptyDumpIsFailure(t *testing.T) {
	staging := t.TempDir()
	f := &fakes{out: ""}
	_, err := f.builder(staging).Database(context.Background(), dbJob())
	if err == nil || !strings.Contains(err.Error(), "no output") {
		t.Fatalf("want no-output error, got %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(staging, "exec-1")); len(entries) != 0 {
		t.Fatalf("leftover files: %v", entries)
	}
}

func TestDatabaseMissingToolFailsFast(t *testing.T) {
	f := &fakes{resolve: "pg_dump not found in PATH"}
	_, err := f.builder(t.TempDir()).Database(context.Background(), dbJob())
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("got %v", err)
	}
}

func TestDatabaseCredentialFileRemoved(t *testing.T) {
	f := &fakes{out: "x"}
	tmp := t.TempDir()
	b := f.builder(t.TempDir())
	b.TempDir = tmp
	if _, err := b.Database(context.Background(), dbJob()); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("credential file not removed: %v", entries)
	}
}

func TestFilesBuildsZipWithPrefixesAndSkipsExcluded(t *testing.T) {
	src1, src2 := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(src1, "a.txt"), []byte("A"), 0o644)
	os.WriteFile(filepath.Join(src1, "skip.tmp"), []byte("T"), 0o644)
	os.MkdirAll(filepath.Join(src1, "sub"), 0o755)
	os.WriteFile(filepath.Join(src1, "sub", "b.txt"), []byte("B"), 0o644)
	os.WriteFile(filepath.Join(src2, "c.txt"), []byte("C"), 0o644)

	cfg := files.Config{Paths: []string{src1, src2}, Exclude: []string{"*.tmp"}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	f := &fakes{}
	res, err := f.builder(t.TempDir()).Files(context.Background(), FilesJob{ExecutionID: "e2", Name: "Docs", Config: cfg, ZipLevel: 6})
	if err != nil {
		t.Fatal(err)
	}
	got := zipEntries(t, res.Path)
	p1 := "1-" + Slug(filepath.Base(src1))
	p2 := "2-" + Slug(filepath.Base(src2))
	want := map[string]string{p1 + "/a.txt": "A", p1 + "/sub/b.txt": "B", p2 + "/c.txt": "C"}
	if len(got) != len(want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("entry %s = %q, want %q", k, got[k], v)
		}
	}
	if res.FilesCount != 3 || res.Bytes != 3 {
		t.Fatalf("counters files=%d bytes=%d", res.FilesCount, res.Bytes)
	}
}

func TestFilesNoMatchIsFailure(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.tmp"), []byte("x"), 0o644)
	cfg := files.Config{Paths: []string{src}, Exclude: []string{"*.tmp"}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	f := &fakes{}
	staging := t.TempDir()
	_, err := f.builder(staging).Files(context.Background(), FilesJob{ExecutionID: "e3", Name: "X", Config: cfg, ZipLevel: 6})
	if err == nil || !strings.Contains(err.Error(), "no files") {
		t.Fatalf("got %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(staging, "e3")); len(entries) != 0 {
		t.Fatalf("leftover: %v", entries)
	}
}

func TestFilesCancelled(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o644)
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakes{}
	_, err := f.builder(t.TempDir()).Files(ctx, FilesJob{ExecutionID: "e4", Name: "X", Config: cfg, ZipLevel: 6})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestFilesReadErrorsLoggedAsWarnings(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o644)
	if err := os.Symlink(filepath.Join(src, "a.txt"), filepath.Join(src, "l")); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	f := &fakes{}
	if _, err := f.builder(t.TempDir()).Files(context.Background(), FilesJob{ExecutionID: "e5", Name: "X", Config: cfg, ZipLevel: 6}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range f.logs {
		if strings.HasPrefix(l, "warn:") && strings.Contains(l, "symlink") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected warning about skipped symlink, logs: %v", f.logs)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/backup/pipeline/ -v`
Expected: FAIL (`undefined: NewBuilder`)

- [ ] **Step 3: Implementasi**

`internal/backup/pipeline/pipeline.go`:
```go
// Package pipeline merangkai sumber (dump/file) menjadi satu artifact ZIP tervalidasi dengan SHA-256.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"vaultory/internal/backup/archive"
	"vaultory/internal/backup/dump"
	"vaultory/internal/backup/files"
	"vaultory/internal/backup/process"
	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

// Deps memungkinkan test mengganti pencarian tool dan eksekusi proses.
type Deps struct {
	Resolve func(dir, name string) (string, error)
	Run     func(ctx context.Context, spec process.Spec, stdout io.Writer) (process.Result, error)
}

func DefaultDeps() Deps { return Deps{Resolve: tools.Resolve, Run: process.Run} }

type Result struct {
	Path       string
	FileName   string
	Size       int64  // ukuran file ZIP
	SHA256     string // checksum file ZIP
	Entries    int    // jumlah entry di ZIP
	FilesCount int64  // jumlah file/entry yang dimasukkan
	Bytes      int64  // total byte sebelum kompresi
}

type DBJob struct {
	ExecutionID string
	Name        string
	Target      domain.DBTarget
	ZipLevel    int
}

type FilesJob struct {
	ExecutionID string
	Name        string
	Config      files.Config
	ZipLevel    int
}

type Builder struct {
	deps       Deps
	stagingDir string
	TempDir    string                                          // folder file kredensial sementara ("" = default OS)
	Now        func() time.Time                                // default time.Now
	OnStage    func(stage domain.Stage)                        // opsional
	Log        func(level string, stage domain.Stage, msg string) // opsional
}

func NewBuilder(deps Deps, stagingDir, tempDir string) *Builder {
	return &Builder{deps: deps, stagingDir: stagingDir, TempDir: tempDir, Now: time.Now}
}

func (b *Builder) stage(s domain.Stage) {
	if b.OnStage != nil {
		b.OnStage(s)
	}
}

func (b *Builder) log(level string, s domain.Stage, msg string) {
	if b.Log != nil {
		b.Log(level, s, msg)
	}
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func Slug(s string) string {
	s = strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "backup"
	}
	return s
}

func ArtifactFileName(jobName string, t time.Time) string {
	return Slug(jobName) + "-" + t.UTC().Format("20060102-150405") + ".zip"
}

func (b *Builder) newWriter(execID, jobName string, level int) (*archive.Writer, string, error) {
	if execID == "" {
		return nil, "", errors.New("execution id is required")
	}
	final := filepath.Join(b.stagingDir, execID, ArtifactFileName(jobName, b.Now()))
	w, err := archive.Create(final, level)
	return w, final, err
}

// Database melakukan dump (streaming) ke dalam satu entry ZIP.
func (b *Builder) Database(ctx context.Context, job DBJob) (Result, error) {
	b.stage(domain.StageDumping)
	b.log("info", domain.StageDumping, fmt.Sprintf("starting %s dump of database %q", job.Target.Type, job.Target.Database))

	toolPath, err := b.deps.Resolve(job.Target.ToolDir, tools.DumpTool(job.Target.Type))
	if err != nil {
		return Result{}, err
	}
	plan, err := dump.Build(job.Target, toolPath, b.TempDir)
	if err != nil {
		return Result{}, err
	}
	defer plan.Cleanup()

	w, final, err := b.newWriter(job.ExecutionID, job.Name, job.ZipLevel)
	if err != nil {
		return Result{}, err
	}
	ew, err := w.NewEntry(plan.EntryName)
	if err != nil {
		w.Abort()
		return Result{}, err
	}
	res, err := b.deps.Run(ctx, plan.Spec, ew)
	if err != nil {
		w.Abort()
		return Result{}, err
	}
	if res.Stderr != "" {
		b.log("warn", domain.StageDumping, "dump tool reported: "+res.Stderr)
	}
	if ew.N() == 0 {
		w.Abort()
		return Result{}, errors.New("dump produced no output")
	}
	return b.finish(w, final)
}

func safeRootName(root string) string {
	base := filepath.Base(root)
	if base == string(filepath.Separator) || base == "." || strings.HasSuffix(base, ":") || strings.HasSuffix(base, `:\`) {
		base = "root"
	}
	return Slug(base)
}

// Files memasukkan semua sumber ke ZIP dengan prefix "<n>-<nama-folder>/".
func (b *Builder) Files(ctx context.Context, job FilesJob) (Result, error) {
	b.stage(domain.StageArchiving)
	w, final, err := b.newWriter(job.ExecutionID, job.Name, job.ZipLevel)
	if err != nil {
		return Result{}, err
	}
	rules := job.Config.Rules()
	for i, root := range job.Config.Paths {
		prefix := fmt.Sprintf("%d-%s", i+1, safeRootName(root))
		b.log("info", domain.StageArchiving, fmt.Sprintf("archiving %s", root))
		skipped, err := files.Walk(root, job.Config, rules, func(e files.Entry) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := w.AddFile(prefix+"/"+e.Rel, e.Abs, e.Info)
			if errors.Is(err, archive.ErrUnsafeName) {
				b.log("warn", domain.StageArchiving, fmt.Sprintf("skipped %s: file name cannot be stored safely in a zip", e.Abs))
				return nil
			}
			return err
		})
		for _, s := range skipped {
			b.log("warn", domain.StageArchiving, fmt.Sprintf("skipped %s: %s", s.Path, s.Reason))
		}
		if err != nil {
			w.Abort()
			return Result{}, err
		}
	}
	if w.Files() == 0 {
		w.Abort()
		return Result{}, errors.New("no files matched the configured sources and rules")
	}
	return b.finish(w, final)
}

func (b *Builder) finish(w *archive.Writer, final string) (Result, error) {
	b.stage(domain.StageValidating)
	nFiles, nBytes := w.Files(), w.Bytes()
	if err := w.Close(); err != nil {
		return Result{}, err
	}
	entries, err := archive.Validate(final)
	if err != nil {
		os.Remove(final)
		return Result{}, err
	}
	sum, size, err := archive.SHA256File(final)
	if err != nil {
		os.Remove(final)
		return Result{}, err
	}
	b.log("info", domain.StageValidating, fmt.Sprintf("artifact ready: %s (%d bytes, sha256 %s)", filepath.Base(final), size, sum))
	return Result{Path: final, FileName: filepath.Base(final), Size: size, SHA256: sum,
		Entries: entries, FilesCount: nFiles, Bytes: nBytes}, nil
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/backup && go test ./internal/backup/pipeline/ -v`
Expected: PASS. Bila `TestFilesCancelled` gagal karena `Walk` tidak sempat memanggil callback (folder kosong?), pastikan file `a.txt` ada — callback dipanggil sekali dan `ctx.Err()` mengembalikan `context.Canceled`.

- [ ] **Step 5: Jalankan seluruh test backup**

Run: `go test ./internal/backup/... -count=1`
Expected: PASS semua paket.

- [ ] **Step 6: Smoke test dengan utilitas nyata (opsional; lewati bila belum terpasang)**

Jika `pg_dump`/`mysqldump` ada di PATH, tulis skrip sekali pakai di scratchpad (bukan di repo) yang memanggil `tools.DetectVersion` dan `Builder.Database` terhadap DB lokal, lalu pastikan ZIP berisi dump non-kosong. Bila belum ada utilitas, catat di PR bahwa verifikasi dengan DB nyata ditunda ke Plan 4 (integration test Docker).

- [ ] **Step 7: Commit**

```bash
git add internal/backup/pipeline
git commit -m "feat(pipeline): build validated zip artifacts from db dumps and file sources"
```

---

### Task 7: Health check database — kompatibilitas dan Checker

**Files:**
- Create: `internal/health/check.go`
- Test: `internal/health/check_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/health/check_test.go`:
```go
package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

func v(major, minor int, flavor tools.Flavor) tools.Version {
	return tools.Version{Major: major, Minor: minor, Patch: -1, Flavor: flavor}
}

func TestCompatible(t *testing.T) {
	cases := []struct {
		name         string
		typ          domain.DBType
		tool, server tools.Version
		ok           bool
		contains     string
	}{
		{"pg same", domain.Postgres, v(16, 2, ""), v(16, 1, ""), true, ""},
		{"pg newer tool", domain.Postgres, v(17, 0, ""), v(15, 4, ""), true, ""},
		{"pg older tool", domain.Postgres, v(14, 0, ""), v(16, 2, ""), false, "older"},
		{"mysql ok", domain.MySQL, v(8, 0, ""), v(8, 0, tools.FlavorMySQL), true, ""},
		{"mysql tool older", domain.MySQL, v(5, 7, ""), v(8, 0, tools.FlavorMySQL), false, "older"},
		{"mysql type vs mariadb server", domain.MySQL, v(8, 0, ""), v(10, 11, tools.FlavorMariaDB), false, "MariaDB"},
		{"mysql type with mariadb client", domain.MySQL, v(10, 19, tools.FlavorMariaDB), v(8, 0, tools.FlavorMySQL), false, "MariaDB"},
		{"mariadb ok", domain.MariaDB, v(11, 4, tools.FlavorMariaDB), v(10, 11, tools.FlavorMariaDB), true, ""},
		{"mariadb type vs mysql server", domain.MariaDB, v(11, 4, tools.FlavorMariaDB), v(8, 0, tools.FlavorMySQL), false, "MySQL"},
	}
	for _, c := range cases {
		ok, msg := Compatible(c.typ, c.tool, c.server)
		if ok != c.ok || (c.contains != "" && !strings.Contains(msg, c.contains)) {
			t.Errorf("%s: ok=%v msg=%q", c.name, ok, msg)
		}
	}
}

type deps struct {
	resolveErr error
	toolVer    tools.Version
	toolErr    error
	serverVer  tools.Version
	latency    time.Duration
	pingErr    error
}

func (d deps) toDeps() Deps {
	return Deps{
		Resolve: func(dir, name string) (string, error) {
			if d.resolveErr != nil {
				return "", d.resolveErr
			}
			return "/fake/" + name, nil
		},
		ToolVersion: func(ctx context.Context, path string) (tools.Version, error) { return d.toolVer, d.toolErr },
		Ping: func(ctx context.Context, tg domain.DBTarget) (tools.Version, time.Duration, error) {
			return d.serverVer, d.latency, d.pingErr
		},
	}
}

func target() domain.DBTarget {
	return domain.DBTarget{Type: domain.Postgres, Host: "h", Port: 5432, User: "u", Password: "topsecret", Database: "d"}
}

func TestCheckHealthy(t *testing.T) {
	c := NewChecker(deps{toolVer: v(16, 2, ""), serverVer: v(16, 1, ""), latency: 42 * time.Millisecond}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Healthy || r.LatencyMS != 42 || r.ToolVersion != "16.2" || r.ServerVersion != "16.1" {
		t.Fatalf("%+v", r)
	}
}

func TestCheckToolMissingIsUnhealthy(t *testing.T) {
	c := NewChecker(deps{resolveErr: errors.New("pg_dump not found in PATH")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy || !strings.Contains(r.Message, "pg_dump") {
		t.Fatalf("%+v", r)
	}
}

func TestCheckToolVersionFailure(t *testing.T) {
	c := NewChecker(deps{toolErr: errors.New("exec format error")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy {
		t.Fatalf("%+v", r)
	}
}

func TestCheckConnectionFailureRedactsPassword(t *testing.T) {
	c := NewChecker(deps{toolVer: v(16, 2, ""), pingErr: errors.New("auth failed for password topsecret")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy || strings.Contains(r.Message, "topsecret") {
		t.Fatalf("%+v", r)
	}
	if r.ToolVersion != "16.2" {
		t.Fatalf("tool version should still be reported: %+v", r)
	}
}

func TestCheckIncompatibleIsDegraded(t *testing.T) {
	c := NewChecker(deps{toolVer: v(14, 0, ""), serverVer: v(16, 2, ""), latency: time.Millisecond}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Degraded || !strings.Contains(r.Message, "older") {
		t.Fatalf("%+v", r)
	}
	if r.ServerVersion != "16.2" {
		t.Fatalf("%+v", r)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/health/ -run 'Compatible|Check' -v`
Expected: FAIL (`undefined: Compatible`)

- [ ] **Step 3: Implementasi**

`internal/health/check.go`:
```go
// Package health memeriksa kesiapan sebuah koneksi database untuk di-backup.
package health

import (
	"context"
	"fmt"
	"strings"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

type Deps struct {
	Resolve     func(dir, name string) (string, error)
	ToolVersion func(ctx context.Context, path string) (tools.Version, error)
	// Ping membuka koneksi, menjalankan query versi, dan mengembalikan versi server + latensi.
	Ping func(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error)
}

func DefaultDeps() Deps {
	return Deps{Resolve: tools.Resolve, ToolVersion: tools.DetectVersion, Ping: realPing}
}

type Checker struct{ deps Deps }

func NewChecker(d Deps) *Checker { return &Checker{deps: d} }

func redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "***")
}

// Check berurutan: utilitas native → koneksi+autentikasi (latensi, versi server) → kompatibilitas versi.
func (c *Checker) Check(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	name := tools.DumpTool(t.Type)
	path, err := c.deps.Resolve(t.ToolDir, name)
	if err != nil {
		return domain.HealthResult{Status: domain.Unhealthy,
			Message: fmt.Sprintf("%s not found: set the tool directory or add it to PATH", name)}
	}
	tv, err := c.deps.ToolVersion(ctx, path)
	if err != nil {
		return domain.HealthResult{Status: domain.Unhealthy,
			Message: fmt.Sprintf("cannot run %s: %s", name, redact(err.Error(), t.Password))}
	}
	res := domain.HealthResult{ToolVersion: tv.String()}

	sv, latency, err := c.deps.Ping(ctx, t)
	if err != nil {
		res.Status = domain.Unhealthy
		res.Message = "cannot connect: " + redact(err.Error(), t.Password)
		return res
	}
	res.LatencyMS = latency.Milliseconds()
	res.ServerVersion = sv.String()

	if ok, msg := Compatible(t.Type, tv, sv); !ok {
		res.Status = domain.Degraded
		res.Message = msg
		return res
	}
	res.Status = domain.Healthy
	res.Message = "OK"
	return res
}

// Compatible memeriksa apakah utilitas dump cocok dengan server.
func Compatible(t domain.DBType, tool, server tools.Version) (bool, string) {
	switch t {
	case domain.Postgres:
		if tool.Major < server.Major {
			return false, fmt.Sprintf("pg_dump %d is older than server %d; install pg_dump %d or newer", tool.Major, server.Major, server.Major)
		}
	case domain.MySQL:
		if server.Flavor == tools.FlavorMariaDB {
			return false, "server is MariaDB; create this connection as type mariadb and use mariadb-dump"
		}
		if tool.Flavor == tools.FlavorMariaDB {
			return false, "the mysqldump found is the MariaDB client; install the MySQL client tools or set the tool directory"
		}
		if tool.Major < server.Major {
			return false, fmt.Sprintf("mysqldump %s is older than server %s; use a mysqldump of the same major version or newer", tool, server)
		}
	case domain.MariaDB:
		if server.Flavor == tools.FlavorMySQL {
			return false, "server is MySQL; create this connection as type mysql and use mysqldump"
		}
	}
	return true, ""
}
```

- [ ] **Step 4: Stub `realPing` agar paket terkompilasi (diganti di Task 8)**

Buat `internal/health/dsn.go` sementara:
```go
package health

import (
	"context"
	"errors"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

func realPing(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error) {
	return tools.Version{}, 0, errors.New("not implemented")
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/health && go test ./internal/health/ -run 'Compatible|Check' -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/health
git commit -m "feat(health): checker with tool detection, version compatibility and redaction"
```

---

### Task 8: DSN dan ping nyata (pgx + MySQL driver)

**Files:**
- Modify: `internal/health/dsn.go` (ganti stub)
- Test: `internal/health/dsn_test.go`

- [ ] **Step 1: Dependensi**

Run: `go get github.com/jackc/pgx/v5 github.com/go-sql-driver/mysql`

- [ ] **Step 2: Test DSN (gagal dulu)**

`internal/health/dsn_test.go`:
```go
package health

import (
	"net/url"
	"testing"

	"github.com/go-sql-driver/mysql"

	"vaultory/internal/domain"
)

func TestPostgresDSNEscapesCredentials(t *testing.T) {
	tg := domain.DBTarget{Type: domain.Postgres, Host: "db.local", Port: 5432, User: "us@er", Password: "p@ss:w/rd#?%", Database: "app db", TLSMode: "require"}
	dsn := PostgresDSN(tg)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.User.Username() != "us@er" || pw != "p@ss:w/rd#?%" {
		t.Fatalf("credentials mangled: %q / %q", u.User.Username(), pw)
	}
	if u.Host != "db.local:5432" || u.Path != "/app db" {
		t.Fatalf("host/path wrong: %s %s", u.Host, u.Path)
	}
	if u.Query().Get("sslmode") != "require" || u.Query().Get("connect_timeout") != "10" {
		t.Fatalf("query wrong: %s", u.RawQuery)
	}
}

func TestPostgresDSNDefaultsToSSLDisable(t *testing.T) {
	dsn := PostgresDSN(domain.DBTarget{Host: "h", Port: 1, User: "u", Database: "d"})
	u, _ := url.Parse(dsn)
	if u.Query().Get("sslmode") != "disable" {
		t.Fatalf("sslmode = %q", u.Query().Get("sslmode"))
	}
}

func TestMySQLDSN(t *testing.T) {
	tg := domain.DBTarget{Type: domain.MySQL, Host: "db.local", Port: 3306, User: "u", Password: "p@ss/word", Database: "app", TLSMode: "verify-full"}
	cfg, err := mysql.ParseDSN(MySQLDSN(tg))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "u" || cfg.Passwd != "p@ss/word" || cfg.Addr != "db.local:3306" || cfg.DBName != "app" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Timeout.Seconds() != 10 {
		t.Fatalf("timeout = %v", cfg.Timeout)
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/health/ -run DSN -v`
Expected: FAIL (`undefined: PostgresDSN`)

- [ ] **Step 4: Implementasi (ganti isi `dsn.go`)**

`internal/health/dsn.go`:
```go
package health

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

const pingTimeout = 15 * time.Second

func sslMode(mode string) string {
	if mode == "" {
		return "disable"
	}
	return mode
}

// PostgresDSN membangun URL koneksi dengan kredensial ter-escape.
func PostgresDSN(t domain.DBTarget) string {
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(t.User, t.Password),
		Host:   net.JoinHostPort(t.Host, strconv.Itoa(t.Port)),
		Path:   "/" + t.Database,
	}
	q := url.Values{}
	q.Set("sslmode", sslMode(t.TLSMode))
	q.Set("connect_timeout", "10")
	u.RawQuery = q.Encode()
	return u.String()
}

// MySQLDSN dipakai untuk MySQL maupun MariaDB.
func MySQLDSN(t domain.DBTarget) string {
	cfg := mysql.NewConfig()
	cfg.User = t.User
	cfg.Passwd = t.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	cfg.DBName = t.Database
	cfg.Timeout = 10 * time.Second
	cfg.ReadTimeout = 10 * time.Second
	switch t.TLSMode {
	case "require":
		cfg.TLSConfig = "skip-verify"
	case "verify-full":
		cfg.TLSConfig = "true"
	default:
		cfg.TLSConfig = "false"
	}
	return cfg.FormatDSN()
}

// realPing membuka koneksi, menjalankan query versi server, dan mengukur waktu total (koneksi + query).
func realPing(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error) {
	var driver, dsn, query string
	switch t.Type {
	case domain.Postgres:
		driver, dsn, query = "pgx", PostgresDSN(t), "SHOW server_version"
	default:
		driver, dsn, query = "mysql", MySQLDSN(t), "SELECT VERSION()"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return tools.Version{}, 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	start := time.Now()
	var raw string
	if err := db.QueryRowContext(ctx, query).Scan(&raw); err != nil {
		return tools.Version{}, 0, err
	}
	latency := time.Since(start)

	v, err := tools.ParseVersion(raw)
	if err != nil {
		return tools.Version{}, latency, err
	}
	switch {
	case t.Type == domain.Postgres:
		v.Flavor = tools.FlavorPostgres
	case v.Flavor != tools.FlavorMariaDB:
		v.Flavor = tools.FlavorMySQL
	}
	return v, latency, nil
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/health && go test ./internal/health/ -v`
Expected: PASS semua (termasuk test Task 7).

- [ ] **Step 6: Verifikasi ping nyata (opsional)**

Bila ada PostgreSQL/MySQL lokal: tulis skrip sekali pakai di scratchpad yang memanggil `health.NewChecker(health.DefaultDeps()).Check(ctx, target)` dan pastikan: DB hidup → `healthy`/`degraded` dengan versi terisi; port salah → `unhealthy` "cannot connect"; password salah → `unhealthy` tanpa password di pesan.

- [ ] **Step 7: Commit**

```bash
git add internal/health go.mod go.sum
git commit -m "feat(health): real postgres/mysql ping with safe DSN construction"
```

---

### Task 9: Penyimpanan riwayat health

**Files:**
- Create: `internal/health/store.go`
- Test: `internal/health/store_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/health/store_test.go`:
```go
package health

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

func seedConn(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO database_connections
		(id,name,db_type,host,port,username,password_enc,database_name,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, "conn-"+id, "postgres", "h", 5432, "u", "enc", "d", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
}

func res(status domain.HealthStatus, msg string) domain.HealthResult {
	return domain.HealthResult{Status: status, LatencyMS: 5, ServerVersion: "16.1", ToolVersion: "16.2", Message: msg}
}

func TestSaveReportsStatusChanges(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	s := NewStore(db)
	ctx := context.Background()

	changed, err := s.Save(ctx, "c1", res(domain.Healthy, "OK"))
	if err != nil || !changed {
		t.Fatalf("first save: changed=%v err=%v", changed, err)
	}
	if changed, _ := s.Save(ctx, "c1", res(domain.Healthy, "OK")); changed {
		t.Fatal("same status must not report change")
	}
	if changed, _ := s.Save(ctx, "c1", res(domain.Unhealthy, "down")); !changed {
		t.Fatal("different status must report change")
	}
}

func TestLatestAndHistory(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	s := NewStore(db)
	ctx := context.Background()

	if r, err := s.Latest(ctx, "c1"); err != nil || r != nil {
		t.Fatalf("empty latest: %v %v", r, err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, st := range []domain.HealthStatus{domain.Healthy, domain.Degraded, domain.Unhealthy} {
		s.now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		if _, err := s.Save(ctx, "c1", res(st, string(st))); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := s.Latest(ctx, "c1")
	if err != nil || latest.Status != domain.Unhealthy || latest.Message != "unhealthy" {
		t.Fatalf("latest = %+v err=%v", latest, err)
	}
	hist, err := s.History(ctx, "c1", 2)
	if err != nil || len(hist) != 2 || hist[0].Status != domain.Unhealthy || hist[1].Status != domain.Degraded {
		t.Fatalf("history = %+v err=%v", hist, err)
	}
	if !hist[0].CheckedAt.Equal(base.Add(2 * time.Minute)) {
		t.Fatalf("checked_at = %v", hist[0].CheckedAt)
	}
}

func TestPrune(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	seedConn(t, db, "c2")
	s := NewStore(db)
	ctx := context.Background()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)

	for i := 0; i < 5; i++ { // 5 baris baru pada c1
		s.now = func() time.Time { return now.Add(-time.Duration(i) * time.Minute) }
		s.Save(ctx, "c1", res(domain.Healthy, "ok"))
	}
	s.now = func() time.Time { return now.AddDate(0, 0, -30) } // 1 baris sangat lama pada c2
	s.Save(ctx, "c2", res(domain.Healthy, "old"))

	if err := s.Prune(ctx, now.AddDate(0, 0, -7), 3); err != nil {
		t.Fatal(err)
	}
	h1, _ := s.History(ctx, "c1", 100)
	h2, _ := s.History(ctx, "c2", 100)
	if len(h1) != 3 {
		t.Fatalf("c1 should keep newest 3, got %d", len(h1))
	}
	if len(h2) != 0 {
		t.Fatalf("c2 old row should be pruned, got %d", len(h2))
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/health/ -run 'Save|Latest|Prune' -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 3: Implementasi**

`internal/health/store.go`:
```go
package health

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

type Record struct {
	ID           string
	ConnectionID string
	domain.HealthResult
	CheckedAt time.Time
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

// Save menyimpan hasil dan melaporkan apakah status berbeda dari hasil sebelumnya (atau ini yang pertama).
func (s *Store) Save(ctx context.Context, connectionID string, r domain.HealthResult) (bool, error) {
	prev, err := s.Latest(ctx, connectionID)
	if err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO health_checks(id, connection_id, status, latency_ms, server_version, tool_version, message, checked_at)
		 VALUES(?,?,?,?,?,?,?,?)`,
		uuid.NewString(), connectionID, string(r.Status), r.LatencyMS, r.ServerVersion, r.ToolVersion, r.Message,
		domain.FormatTime(s.now()))
	if err != nil {
		return false, err
	}
	return prev == nil || prev.Status != r.Status, nil
}

const selectCols = `id, connection_id, status, latency_ms, server_version, tool_version, message, checked_at`

func scan(row interface{ Scan(...any) error }) (Record, error) {
	var rec Record
	var status, checked string
	if err := row.Scan(&rec.ID, &rec.ConnectionID, &status, &rec.LatencyMS, &rec.ServerVersion,
		&rec.ToolVersion, &rec.Message, &checked); err != nil {
		return Record{}, err
	}
	rec.Status = domain.HealthStatus(status)
	t, err := domain.ParseTime(checked)
	if err != nil {
		return Record{}, err
	}
	rec.CheckedAt = t
	return rec, nil
}

// Latest mengembalikan nil bila belum ada riwayat.
func (s *Store) Latest(ctx context.Context, connectionID string) (*Record, error) {
	rec, err := scan(s.db.QueryRowContext(ctx,
		`SELECT `+selectCols+` FROM health_checks WHERE connection_id = ?
		 ORDER BY checked_at DESC, rowid DESC LIMIT 1`, connectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// History mengembalikan hasil terbaru lebih dulu.
func (s *Store) History(ctx context.Context, connectionID string, limit int) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+selectCols+` FROM health_checks WHERE connection_id = ?
		 ORDER BY checked_at DESC, rowid DESC LIMIT ?`, connectionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		rec, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Prune menghapus baris lebih tua dari olderThan, lalu menyisakan maxPerConnection terbaru per koneksi.
func (s *Store) Prune(ctx context.Context, olderThan time.Time, maxPerConnection int) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM health_checks WHERE checked_at < ?`, domain.FormatTime(olderThan)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM health_checks WHERE rowid IN (
			SELECT rowid FROM (
				SELECT rowid, ROW_NUMBER() OVER (PARTITION BY connection_id ORDER BY checked_at DESC, rowid DESC) AS rn
				FROM health_checks)
			WHERE rn > ?)`, maxPerConnection)
	return err
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/health && go test ./internal/health/ -v`
Expected: PASS. Catatan: `health_checks` memakai PK `TEXT`, tetapi SQLite tetap menyediakan `rowid` implisit sehingga `rowid` valid untuk pengurutan stabil.

- [ ] **Step 5: Jalankan seluruh suite, vet, format**

Run: `gofmt -l . ; go vet ./... && go test ./... -count=1`
Expected: `gofmt -l` kosong, vet bersih, semua test PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/health
git commit -m "feat(health): persist health history with change detection and pruning"
```

---

## Self-Review (Plan 2)

- **Spec coverage:** §6.1 proses tanpa shell + redaksi + cancel (Task 1); §6.2 dump postgres/mysql/mariadb, kredensial via file sementara 0600, mapping TLS, validasi anti option-injection, entry `.dump`/`.sql`, gagal bila kosong (Task 5, 6); §6.3 file config/include/exclude/hidden/symlink/prefix/fail_on_read_error/warning (Task 4, 6); §6.4 ZIP streaming `.partial`→rename, level 0..9, nama entry aman, validasi + SHA-256 (Task 3, 6); §7 health check: tool, koneksi+auth, versi, kompatibilitas, latensi, redaksi, riwayat + deteksi perubahan + pruning (Task 7–9). Staging per eksekusi `<staging>/<execID>/` selaras dengan §5 (retry upload memakai artifact yang sama).
- **Belum di plan ini (sengaja):** scheduler health berkala, gate health sebelum dump, event SSE `health.changed` (Plan 4, butuh repo koneksi + dekripsi password); upload (Plan 3); dashboard uptime 24 jam (Plan 4); Job Object Windows (Plan 5).
- **Placeholder scan:** tidak ada TBD/TODO; satu stub `realPing` di Task 7 Step 4 eksplisit diganti penuh di Task 8 Step 4.
- **Konsistensi tipe:** `domain.DBTarget/DBType/Stage/HealthResult/HealthStatus` (Task 0) dipakai identik di `dump`, `pipeline`, `health`. `process.Spec{Path,Args,Env,Redact}` & `process.Run(ctx, spec, io.Writer)` konsisten di `tools`, `dump`, `pipeline`. `archive.Writer` (`Create`, `NewEntry`, `AddFile`, `Files`, `Bytes`, `Close`, `Abort`) + `Validate` + `SHA256File` konsisten di `pipeline`. `pipeline.NewBuilder(deps, staging, tempDir)` + field `Now/OnStage/Log/TempDir` konsisten di test. `health.Deps{Resolve,ToolVersion,Ping}`, `tools.Version{Major,Minor,Patch,Flavor,Raw}` konsisten.
- **Risiko untuk diverifikasi saat eksekusi:** (1) tes symlink di Windows dilewati bila tidak ada hak; jalankan di Linux/CI. (2) `Walk` memakai `EvalSymlinks` pada root sehingga `Rel` konsisten; di Windows path 8.3 dari `t.TempDir()` tetap valid. (3) `PGPASSFILE` di Windows: file di `%TEMP%` milik user cukup; tidak ada pengecekan permission oleh libpq di Windows. (4) Dump nyata terhadap DB sungguhan baru diverifikasi di integration test Plan 4.
