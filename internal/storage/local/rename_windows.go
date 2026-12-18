//go:build windows

package local

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// errSharingViolation = ERROR_SHARING_VIOLATION (tidak diekspor oleh paket syscall).
const errSharingViolation = syscall.Errno(32)

// renameReplace mengganti dst dengan src. MoveFileEx dapat gagal sementara (ACCESS_DENIED /
// SHARING_VIOLATION) saat dst sedang diganti atau dipindai, jadi dicoba ulang secara terbatas.
func renameReplace(src, dst string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) && !errors.Is(err, errSharingViolation) {
			return err
		}
		time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
	}
	return err
}
