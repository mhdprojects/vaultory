package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func newProv(t *testing.T) (*Provider, string) {
	t.Helper()
	base := t.TempDir()
	p, err := New(Config{BasePath: base}, storage.Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	return p, base
}

func TestNewRequiresAbsolutePath(t *testing.T) {
	if _, err := New(Config{BasePath: "relative/dir"}, storage.Secrets{}); err == nil {
		t.Fatal("relative base_path must be rejected")
	}
	if _, err := New(Config{}, storage.Secrets{}); err == nil {
		t.Fatal("empty base_path must be rejected")
	}
}

func TestUploadStatListDelete(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	if err := p.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	if err := p.Upload(ctx, "db-a/job/y.zip", strings.NewReader("hello!"), -1); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(base, "db-a", "job", "x.zip"))
	if string(data) != "hello" {
		t.Fatalf("content = %q", data)
	}
	obj, err := p.Stat(ctx, "db-a/job/x.zip")
	if err != nil || obj.Size != 5 || obj.Key != "db-a/job/x.zip" {
		t.Fatalf("stat = %+v %v", obj, err)
	}
	list, err := p.List(ctx, "db-a/job")
	if err != nil || len(list) != 2 || list[0].Key != "db-a/job/x.zip" || list[1].Key != "db-a/job/y.zip" {
		t.Fatalf("list = %+v %v", list, err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stat(ctx, "db-a/job/x.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("stat after delete: %v", err)
	}
	if err := p.Delete(ctx, "db-a/job/x.zip"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if list, err := p.List(ctx, "nope"); err != nil || len(list) != 0 {
		t.Fatalf("list of missing prefix: %v %v", list, err)
	}
}

func TestTraversalRejected(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	for _, key := range []string{"../evil.zip", "/etc/passwd", "a/../../evil"} {
		if err := p.Upload(ctx, key, strings.NewReader("x"), 1); err == nil {
			t.Errorf("upload %q must fail", key)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(base), "evil.zip")); err == nil {
		t.Fatal("file escaped base path")
	}
}

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n > 0 {
		f.n--
		p[0] = 'x'
		return 1, nil
	}
	return 0, errors.New("network lost")
}

func TestFailedUploadLeavesNoFiles(t *testing.T) {
	p, base := newProv(t)
	if err := p.Upload(context.Background(), "a/x.zip", &failingReader{n: 3}, -1); err == nil {
		t.Fatal("expected error")
	}
	var found []string
	filepath.WalkDir(base, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("leftover files: %v", found)
	}
}

func TestSizeMismatchFails(t *testing.T) {
	p, base := newProv(t)
	err := p.Upload(context.Background(), "x.zip", strings.NewReader("abc"), 10)
	if err == nil {
		t.Fatal("size mismatch must fail")
	}
	if _, statErr := os.Stat(filepath.Join(base, "x.zip")); statErr == nil {
		t.Fatal("final file must not exist after size mismatch")
	}
}

func TestListIgnoresPartialFiles(t *testing.T) {
	p, base := newProv(t)
	os.WriteFile(filepath.Join(base, "a.zip.partial"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(base, "b.zip"), []byte("x"), 0o644)
	list, _ := p.List(context.Background(), "")
	if len(list) != 1 || list[0].Key != "b.zip" {
		t.Fatalf("list = %+v", list)
	}
}

var _ io.Reader = (*failingReader)(nil)

func TestOpen(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	if err := p.Upload(ctx, "a/x.zip", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	f, err := p.Open(ctx, "a/x.zip")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "hello" {
		t.Fatalf("got %q", b)
	}
	if _, err := p.Open(ctx, "a/missing.zip"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := p.Open(ctx, "a"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("directory: %v", err)
	}
	if _, err := p.Open(ctx, "../etc/passwd"); err == nil {
		t.Fatal("traversal must be rejected")
	}
	os.WriteFile(filepath.Join(base, "a", ".x.zip.1.partial"), []byte("x"), 0o600)
	if _, err := p.Open(ctx, "a/.x.zip.1.partial"); err == nil {
		t.Fatal("internal partial file must not be openable")
	}
}
