//go:build windows

package local

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Destination yang sedang terbuka (mis. dipindai) membuat MoveFileEx gagal sementara; renameReplace harus mencoba ulang.
func TestRenameReplaceRetriesTransientDenial(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dst) // tanpa FILE_SHARE_DELETE: rename-over ditolak selama terbuka
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		f.Close()
	}()
	if err := renameReplace(src, dst); err != nil {
		t.Fatalf("renameReplace: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "new" {
		t.Fatalf("dst = %q", b)
	}
}

func TestRenameReplaceReturnsOtherErrors(t *testing.T) {
	dir := t.TempDir()
	if err := renameReplace(filepath.Join(dir, "missing"), filepath.Join(dir, "dst")); err == nil {
		t.Fatal("expected error for missing source")
	}
}
