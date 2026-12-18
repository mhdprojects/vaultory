//go:build !windows

package pipeline

import (
	"os"
	"testing"
)

func makeUnreadable(t *testing.T, path string) bool {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits are not enforced")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Skipf("chmod not supported: %v", err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })
	return true
}
