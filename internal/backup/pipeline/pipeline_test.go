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

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	return entries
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
	if entries := mustReadDir(t, filepath.Join(staging, "exec-1")); len(entries) != 1 {
		t.Fatalf("staging should contain only the zip, got %v", entries)
	}
}

func TestDatabaseFailureLeavesNoArtifact(t *testing.T) {
	staging := t.TempDir()
	f := &fakes{out: "partial", runErr: errors.New("pg_dump exited with code 1")}
	if _, err := f.builder(staging).Database(context.Background(), dbJob()); err == nil {
		t.Fatal("expected error")
	}
	entries := mustReadDir(t, filepath.Join(staging, "exec-1"))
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
	if entries := mustReadDir(t, filepath.Join(staging, "exec-1")); len(entries) != 0 {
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
	if entries := mustReadDir(t, tmp); len(entries) != 0 {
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
	if entries := mustReadDir(t, filepath.Join(staging, "e3")); len(entries) != 0 {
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

func TestFilesSkippedSymlinkLoggedAsWarning(t *testing.T) {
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

func TestExecutionIDValidation(t *testing.T) {
	bad := []string{"", ".", "..", "../x", "a/b", `a\b`, "/abs", "x/..", `..\x`, "a/", "C:foo"}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o644)
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	for _, id := range bad {
		staging := t.TempDir()
		f := &fakes{out: "x"}
		job := dbJob()
		job.ExecutionID = id
		if _, err := f.builder(staging).Database(context.Background(), job); err == nil || !strings.Contains(err.Error(), "execution id") {
			t.Errorf("Database(%q): want execution id error, got %v", id, err)
		}
		if _, err := f.builder(staging).Files(context.Background(), FilesJob{ExecutionID: id, Name: "X", Config: cfg, ZipLevel: 6}); err == nil || !strings.Contains(err.Error(), "execution id") {
			t.Errorf("Files(%q): want execution id error, got %v", id, err)
		}
		if entries := mustReadDir(t, staging); len(entries) != 0 {
			t.Errorf("id %q wrote into staging: %v", id, entries)
		}
	}
	f := &fakes{out: "x"}
	job := dbJob()
	job.ExecutionID = "0b9f2c1e-aaaa_bbbb.1"
	if _, err := f.builder(t.TempDir()).Database(context.Background(), job); err != nil {
		t.Fatalf("normal id rejected: %v", err)
	}
}

func TestDatabaseCancelledLeavesNothing(t *testing.T) {
	staging := t.TempDir()
	tmp := t.TempDir()
	f := &fakes{}
	b := f.builder(staging)
	b.TempDir = tmp
	b.deps.Run = func(ctx context.Context, spec process.Spec, stdout io.Writer) (process.Result, error) {
		io.WriteString(stdout, "partial data")
		return process.Result{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Database(ctx, dbJob()); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if entries := mustReadDir(t, filepath.Join(staging, "exec-1")); len(entries) != 0 {
		t.Fatalf("leftover: %v", entries)
	}
	if entries := mustReadDir(t, tmp); len(entries) != 0 {
		t.Fatalf("credential leftover: %v", entries)
	}
}

func TestDatabaseCredentialFileRemovedOnFailure(t *testing.T) {
	tmp := t.TempDir()
	f := &fakes{out: "x", runErr: errors.New("boom")}
	b := f.builder(t.TempDir())
	b.TempDir = tmp
	if _, err := b.Database(context.Background(), dbJob()); err == nil {
		t.Fatal("expected error")
	}
	if entries := mustReadDir(t, tmp); len(entries) != 0 {
		t.Fatalf("credential file not removed after failure: %v", entries)
	}
}

func TestDatabaseCredentialFileRemovedBeforeValidation(t *testing.T) {
	tmp := t.TempDir()
	f := &fakes{out: "x"}
	b := f.builder(t.TempDir())
	b.TempDir = tmp
	atValidate := -1
	b.OnStage = func(s domain.Stage) {
		if s == domain.StageValidating {
			atValidate = len(mustReadDir(t, tmp))
		}
	}
	if _, err := b.Database(context.Background(), dbJob()); err != nil {
		t.Fatal(err)
	}
	if atValidate != 0 {
		t.Fatalf("credential file still present when validation started (%d entries)", atValidate)
	}
}

func TestFinishValidationFailureRemovesArtifact(t *testing.T) {
	staging := t.TempDir()
	f := &fakes{out: strings.Repeat("a", 100000)}
	b := f.builder(staging)
	// Rusak data entry di .partial sebelum Close agar CRC tidak cocok saat Validate.
	b.OnStage = func(s domain.Stage) {
		if s != domain.StageValidating {
			return
		}
		parts, _ := filepath.Glob(filepath.Join(staging, "exec-1", "*.partial"))
		if len(parts) != 1 {
			t.Errorf("want one partial, got %v", parts)
			return
		}
		fh, err := os.OpenFile(parts[0], os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer fh.Close()
		fh.WriteAt([]byte("CORRUPTED-BYTES"), 200)
	}
	job := dbJob()
	job.ZipLevel = 0
	if _, err := b.Database(context.Background(), job); err == nil {
		t.Fatal("expected validation error")
	}
	if entries := mustReadDir(t, filepath.Join(staging, "exec-1")); len(entries) != 0 {
		t.Fatalf("artifact not removed: %v", entries)
	}
}

func lockedSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "good.txt"), []byte("G"), 0o644)
	locked := filepath.Join(src, "locked.txt")
	os.WriteFile(locked, []byte("L"), 0o644)
	makeUnreadable(t, locked)
	return src
}

func TestFilesUnopenableSourceIsSkippedWithWarning(t *testing.T) {
	src := lockedSource(t)
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	f := &fakes{}
	res, err := f.builder(t.TempDir()).Files(context.Background(), FilesJob{ExecutionID: "e6", Name: "X", Config: cfg, ZipLevel: 6})
	if err != nil {
		t.Fatalf("unreadable file must not abort job: %v", err)
	}
	got := zipEntries(t, res.Path)
	if len(got) != 1 {
		t.Fatalf("entries = %v", got)
	}
	warned := false
	for _, l := range f.logs {
		if strings.HasPrefix(l, "warn:") && strings.Contains(l, "locked.txt") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected warning for locked.txt, logs: %v", f.logs)
	}
}

func TestFilesUnopenableSourceAbortsWhenFailOnReadError(t *testing.T) {
	src := lockedSource(t)
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip, FailOnReadError: true}
	f := &fakes{}
	staging := t.TempDir()
	_, err := f.builder(staging).Files(context.Background(), FilesJob{ExecutionID: "e7", Name: "X", Config: cfg, ZipLevel: 6})
	if !errors.Is(err, archive.ErrSourceOpen) {
		t.Fatalf("want ErrSourceOpen, got %v", err)
	}
	if entries := mustReadDir(t, filepath.Join(staging, "e7")); len(entries) != 0 {
		t.Fatalf("leftover: %v", entries)
	}
}

func TestFilesCancelAfterLastFileIsNotSuccess(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o644)
	cfg := files.Config{Paths: []string{src}, IncludeHidden: true, Symlinks: files.SymlinkSkip}
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakes{}
	b := f.builder(t.TempDir())
	b.afterWalk = cancel // batal tepat setelah file terakhir selesai disalin
	staging := b.stagingDir
	_, err := b.Files(ctx, FilesJob{ExecutionID: "e8", Name: "X", Config: cfg, ZipLevel: 6})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if entries := mustReadDir(t, filepath.Join(staging, "e8")); len(entries) != 0 {
		t.Fatalf("artifact or partial left behind: %v", entries)
	}
}
