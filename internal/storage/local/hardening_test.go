package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"vaultory/internal/storage"
)

func listFiles(t *testing.T, base string) []string {
	t.Helper()
	var found []string
	filepath.WalkDir(base, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	return found
}

func TestListSymlinkedBase(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	p, err := New(Config{BasePath: link}, storage.Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Upload(ctx, "a/b/x.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "top.zip"), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := p.List(ctx, "")
	if err != nil || len(list) != 2 || list[0].Key != "a/b/x.zip" || list[1].Key != "top.zip" {
		t.Fatalf("list = %+v %v", list, err)
	}
	list, err = p.List(ctx, "a")
	if err != nil || len(list) != 1 || list[0].Key != "a/b/x.zip" {
		t.Fatalf("list a = %+v %v", list, err)
	}
}

func TestListSymlinkedPrefixDirInsideRoot(t *testing.T) {
	p, base := newProv(t)
	if err := os.MkdirAll(filepath.Join(base, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "real", "ok.zip"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "alias")); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	list, err := p.List(context.Background(), "alias")
	if err != nil || len(list) != 1 || list[0].Key != "alias/ok.zip" {
		t.Fatalf("list = %+v %v", list, err)
	}
}

func TestListSymlinkedBaseEscapeBlocked(t *testing.T) {
	real := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(real, "esc")); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	p, _ := New(Config{BasePath: link}, storage.Secrets{})
	if list, err := p.List(context.Background(), "esc"); err == nil {
		t.Fatalf("escaping prefix must fail, got %v", list)
	}
}

func TestConcurrentUploadsSameKey(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	a := strings.Repeat("A", 1<<20)
	b := strings.Repeat("B", 1<<20+7)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []string{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = p.Upload(ctx, "k/x.zip", strings.NewReader(c), int64(len(c)))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(base, "k", "x.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != a && string(data) != b {
		t.Fatalf("content corrupted (len %d)", len(data))
	}
	if f := listFiles(t, base); len(f) != 1 {
		t.Fatalf("leftover files: %v", f)
	}
}

func TestStalePartialNotReused(t *testing.T) {
	p, base := newProv(t)
	os.WriteFile(filepath.Join(base, "x.zip.partial"), []byte("stale-stale-stale"), 0o600)
	if err := p.Upload(context.Background(), "x.zip", strings.NewReader("new"), 3); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(base, "x.zip"))
	if string(data) != "new" {
		t.Fatalf("content = %q", data)
	}
}

func TestOverwriteReplacesContent(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	p.Upload(ctx, "x.zip", strings.NewReader("first-long-content"), -1)
	if err := p.Upload(ctx, "x.zip", strings.NewReader("second"), 6); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(base, "x.zip"))
	if string(data) != "second" {
		t.Fatalf("content = %q", data)
	}
}

type cancelReader struct {
	cancel context.CancelFunc
	sent   bool
}

func (c *cancelReader) Read(p []byte) (int, error) {
	if !c.sent {
		c.sent = true
		p[0] = 'x'
		c.cancel()
		return 1, nil
	}
	p[0] = 'y'
	return 1, nil
}

func TestCancelMidUploadLeavesNothing(t *testing.T) {
	p, base := newProv(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := p.Upload(ctx, "a/x.zip", &cancelReader{cancel: cancel}, -1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if f := listFiles(t, base); len(f) != 0 {
		t.Fatalf("leftover files: %v", f)
	}
}

type countReader struct{ n int64 }

func (c *countReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	c.n += int64(len(p))
	return len(p), nil
}

func TestSizeMismatchBoundsDiskUse(t *testing.T) {
	p, base := newProv(t)
	cr := &countReader{}
	if err := p.Upload(context.Background(), "x.zip", cr, 5); err == nil {
		t.Fatal("oversized body must fail")
	}
	if cr.n > 6 {
		t.Fatalf("read %d bytes, want at most 6", cr.n)
	}
	if f := listFiles(t, base); len(f) != 0 {
		t.Fatalf("leftover files: %v", f)
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits not meaningful on windows")
	}
	p, base := newProv(t)
	if err := p.Upload(context.Background(), "a/b/x.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(base, "a"):         0o700,
		filepath.Join(base, "a", "b"):    0o700,
		filepath.Join(base, "a/b/x.zip"): 0o600,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s perm = %o, want %o", path, st.Mode().Perm(), want)
		}
	}
}

func TestInternalNamesRejected(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(base, "x.zip.partial"), []byte("x"), 0o600)
	for _, key := range []string{"x.zip.partial", "a/y.partial", ".vaultory-probe-1", "a/.vaultory-probe-abc"} {
		if err := p.Upload(ctx, key, strings.NewReader("x"), 1); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("upload %q: %v", key, err)
		}
		if _, err := p.Stat(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("stat %q: %v", key, err)
		}
		if err := p.Delete(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("delete %q: %v", key, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "x.zip.partial")); err != nil {
		t.Error("internal file must not be deleted")
	}
}

func TestDeleteRefusesDirectories(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	p.Upload(ctx, "d/x.zip", strings.NewReader("x"), 1)
	err := p.Delete(ctx, "d")
	if !errors.Is(err, storage.ErrInvalidKey) && !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("delete dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "d", "x.zip")); err != nil {
		t.Fatal("directory contents were removed")
	}
	os.MkdirAll(filepath.Join(base, "empty"), 0o700)
	if err := p.Delete(ctx, "empty"); err == nil {
		t.Fatal("deleting empty dir must fail")
	}
	if _, err := os.Stat(filepath.Join(base, "empty")); err != nil {
		t.Fatal("empty dir removed")
	}
}

func TestDeletePrunesEmptyParents(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	p.Upload(ctx, "a/b/c/x.zip", strings.NewReader("x"), 1)
	p.Upload(ctx, "a/keep.zip", strings.NewReader("x"), 1)
	if err := p.Delete(ctx, "a/b/c/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "a", "b")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a/b should be pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "a", "keep.zip")); err != nil {
		t.Fatal("a/keep.zip must remain")
	}
	p.Delete(ctx, "a/keep.zip")
	if _, err := os.Stat(filepath.Join(base, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a should be pruned")
	}
	if _, err := os.Stat(base); err != nil {
		t.Fatal("base must never be pruned")
	}
}

func TestStatNotFoundVariants(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(base, "file"), []byte("x"), 0o600)
	_, err := p.Stat(ctx, "file/child.zip")
	if !errors.Is(err, storage.ErrNotFound) || !strings.Contains(err.Error(), "file/child.zip") {
		t.Fatalf("parent is file: %v", err)
	}
	if err := os.Symlink(filepath.Join(base, "missing"), filepath.Join(base, "dangling.zip")); err == nil {
		if _, err := p.Stat(ctx, "dangling.zip"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("dangling symlink: %v", err)
		}
	}
	_, err = p.Stat(ctx, "nope.zip")
	if !errors.Is(err, storage.ErrNotFound) || !strings.Contains(err.Error(), "nope.zip") {
		t.Fatalf("missing: %v", err)
	}
	os.MkdirAll(filepath.Join(base, "dir"), 0o700)
	if _, err := p.Stat(ctx, "dir"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("dir: %v", err)
	}
}

func TestListHonoursContext(t *testing.T) {
	p, _ := newProv(t)
	p.Upload(context.Background(), "x.zip", strings.NewReader("x"), 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	list, err := p.List(ctx, "")
	if !errors.Is(err, context.Canceled) || list != nil {
		t.Fatalf("list = %v err = %v", list, err)
	}
}

func TestCheckSegmentsWindowsRules(t *testing.T) {
	bad := []string{
		"a/file:stream", "C:evil", "a/CON", "nul.txt", "a/aux.tar.gz", "COM1", "lpt9.zip",
		"a/trail.", "a/trail ", "dir./x.zip", "a/CONIN$", "conout$.txt", "a/b?c", "a/b*c",
	}
	for _, k := range bad {
		if err := checkSegments(k, "windows"); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("windows %q: want ErrInvalidKey, got %v", k, err)
		}
	}
	for _, k := range []string{"a/b.zip", "console/x", "com10/x", "a/b:1.zip", "a/CON.", "a/CON"} {
		if err := checkSegments(k, "linux"); err != nil {
			t.Errorf("linux %q must pass: %v", k, err)
		}
	}
	for _, k := range []string{"a/b.zip", "console/x", "com10/x"} {
		if err := checkSegments(k, "windows"); err != nil {
			t.Errorf("windows %q must pass: %v", k, err)
		}
	}
}

func TestReservedWinNames(t *testing.T) {
	for _, s := range []string{"CON", "con.txt", "PRN", "AUX", "NUL", "COM1", "lpt9", "CONIN$", "conout$", "CONIN$.txt"} {
		if !reservedWin(s) {
			t.Errorf("%q must be reserved", s)
		}
	}
	for _, s := range []string{"CONSOLE", "COM0", "COM10", "x", "CONIN", "LPT"} {
		if reservedWin(s) {
			t.Errorf("%q must not be reserved", s)
		}
	}
}
