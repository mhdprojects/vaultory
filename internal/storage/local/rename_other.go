//go:build !windows

package local

import "os"

func renameReplace(src, dst string) error { return os.Rename(src, dst) }
