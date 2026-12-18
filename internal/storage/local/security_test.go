package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func TestWindowsRejectedKeys(t *testing.T) {
	p, base := newProv(t)
	ctx := context.Background()
	keys := []string{
		"a/file:stream", "file.zip:$DATA", "C:evil", "a/CON", "nul.txt", "a/aux.tar.gz",
		"COM1", "lpt9.zip", "com5.x", "a/trail.", "a/trail ", "dir./x.zip", "dir /x.zip",
	}
	for _, key := range keys {
		err := p.Upload(ctx, key, strings.NewReader("x"), 1)
		if runtime.GOOS == "windows" {
			if !errors.Is(err, storage.ErrInvalidKey) {
				t.Errorf("upload %q on windows: want ErrInvalidKey, got %v", key, err)
			}
			if _, err := p.Stat(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
				t.Errorf("stat %q on windows: want ErrInvalidKey, got %v", key, err)
			}
		}
	}
	if runtime.GOOS == "windows" {
		ents, _ := os.ReadDir(base)
		if len(ents) != 0 {
			t.Fatalf("rejected keys created files: %v", ents)
		}
	}
}

func TestColonAcceptedOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("colon is rejected on windows")
	}
	p, _ := newProv(t)
	if err := p.Upload(context.Background(), "a/b:1.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
}

func TestSymlinkEscapeBlocked(t *testing.T) {
	p, base := newProv(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.zip"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "link")); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	ctx := context.Background()
	if err := p.Upload(ctx, "link/evil.zip", strings.NewReader("x"), 1); err == nil {
		t.Error("upload through escaping symlink must fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.zip")); err == nil {
		t.Error("file written outside root")
	}
	if err := p.Delete(ctx, "link/secret.zip"); err == nil {
		t.Error("delete through escaping symlink must fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.zip")); err != nil {
		t.Error("outside file was deleted")
	}
	if _, err := p.Stat(ctx, "link/secret.zip"); err == nil {
		t.Error("stat through escaping symlink must fail")
	}
	if list, err := p.List(ctx, "link"); err == nil {
		t.Errorf("list through escaping symlink must fail, got %v", list)
	}
	list, err := p.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		t.Errorf("symlink entries must not be listed: %+v", o)
	}
}

func TestSymlinkFileEscapeBlocked(t *testing.T) {
	p, base := newProv(t)
	outside := filepath.Join(t.TempDir(), "target.zip")
	if err := os.Symlink(outside, filepath.Join(base, "x.zip")); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	// dangling symlink to outside: must not be created through
	if err := p.Upload(context.Background(), "x.zip", strings.NewReader("x"), 1); err == nil {
		t.Error("upload over escaping symlink must fail")
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("file created outside root")
	}
}

func TestSymlinkInsideRootAllowed(t *testing.T) {
	p, base := newProv(t)
	if err := os.MkdirAll(filepath.Join(base, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "alias")); err != nil {
		t.Skipf("cannot create symlink on this system: %v", err)
	}
	if err := p.Upload(context.Background(), "alias/ok.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("symlink within root should work: %v", err)
	}
}
