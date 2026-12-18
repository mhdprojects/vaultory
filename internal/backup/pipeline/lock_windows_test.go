//go:build windows

package pipeline

import (
	"syscall"
	"testing"
)

// makeUnreadable mengunci file secara eksklusif (share mode 0) selama test berjalan.
func makeUnreadable(t *testing.T, path string) bool {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Skipf("cannot lock file: %v", err)
	}
	t.Cleanup(func() { syscall.CloseHandle(h) })
	return true
}
