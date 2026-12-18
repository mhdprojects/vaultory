package files

import (
	"fmt"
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
		if err := checkRegularRoot(root, st.Mode()); err != nil {
			return nil, err
		}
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

// checkRegularRoot menolak root non-direktori yang bukan file biasa (FIFO, device, socket).
func checkRegularRoot(root string, mode fs.FileMode) error {
	if !mode.IsRegular() {
		return fmt.Errorf("files: root %q is not a regular file or directory", root)
	}
	return nil
}
