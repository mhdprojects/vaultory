// Package local menyimpan artifact di filesystem lokal.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"

	"vaultory/internal/storage"
)

const (
	dirPerm  = 0o700
	filePerm = 0o600

	partialSuffix = ".partial"
	probePrefix   = ".vaultory-probe-"
)

type Config struct {
	BasePath string `json:"base_path"`
}

type Provider struct {
	base string
	// renameMu menyerialkan langkah rename untuk path akhir yang sama (kunci: path penuh bersih).
	renameMu sync.Map // string -> *sync.Mutex
}

// lockFinal mengunci path akhir dan mengembalikan fungsi pembuka kunci.
func (p *Provider) lockFinal(full string) func() {
	m, _ := p.renameMu.LoadOrStore(filepath.Clean(full), new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// reservedWin adalah nama device Windows yang tidak boleh dipakai sebagai segmen (dengan/tanpa ekstensi).
func reservedWin(seg string) bool {
	name := seg
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(strings.TrimRight(name, " "))
	switch name {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(name) == 4 && (strings.HasPrefix(name, "COM") || strings.HasPrefix(name, "LPT")) && name[3] >= '1' && name[3] <= '9' {
		return true
	}
	return false
}

// checkSegments menolak segmen yang berbahaya di Windows: ':' (ADS/drive), nama device, titik/spasi di ujung.
// goos disuntikkan agar aturan Windows dapat diuji di OS mana pun; di luar "windows" tidak ada pembatasan.
func checkSegments(k, goos string) error {
	if goos != "windows" {
		return nil
	}
	for _, seg := range strings.Split(k, "/") {
		switch {
		case strings.ContainsAny(seg, ":<>\"|?*"):
			return fmt.Errorf("%w: character not allowed on windows in %q", storage.ErrInvalidKey, seg)
		case strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " "):
			return fmt.Errorf("%w: segment %q ends with dot or space", storage.ErrInvalidKey, seg)
		case reservedWin(seg):
			return fmt.Errorf("%w: reserved device name %q", storage.ErrInvalidKey, seg)
		}
	}
	return nil
}

// isHidden: nama internal (file sementara upload dan probe Test) yang tidak boleh diakses sebagai objek.
func isHidden(name string) bool {
	return strings.HasSuffix(name, partialSuffix) || strings.HasPrefix(name, probePrefix)
}

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// errDangling menandai symlink menggantung di dalam jalur yang diperiksa contain.
var errDangling = errors.New("local: dangling symlink")

// contain memastikan path (setelah resolusi symlink pada bagian yang sudah ada) tetap di dalam base.
// Catatan: ada celah TOCTOU kecil bila proses lain dengan hak tulis ke base mengganti symlink
// di antara pengecekan dan pemakaian; base diasumsikan hanya ditulis oleh Vaultory.
func (p *Provider) contain(full string) error {
	evalBase, err := filepath.EvalSymlinks(p.base)
	if err != nil {
		if isNotExist(err) {
			return nil // base belum ada: belum ada symlink yang bisa dilewati
		}
		return err
	}
	cur := full
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				if isNotExist(err) {
					return fmt.Errorf("%w: %q", errDangling, cur)
				}
				return fmt.Errorf("local: cannot resolve %q: %w", cur, err)
			}
			rel, err := filepath.Rel(evalBase, resolved)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("local: path escapes base path via symlink")
			}
			return nil
		} else if !isNotExist(err) {
			return err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

func New(cfg Config, _ storage.Secrets) (*Provider, error) {
	if cfg.BasePath == "" || !filepath.IsAbs(cfg.BasePath) {
		return nil, errors.New("local: base_path must be an absolute path")
	}
	return &Provider{base: filepath.Clean(cfg.BasePath)}, nil
}

// resolve mengubah key menjadi path absolut yang dijamin berada di bawah base.
func (p *Provider) resolve(key string) (string, error) {
	k, err := storage.CleanKey(key)
	if err != nil {
		return "", err
	}
	if err := checkSegments(k, runtime.GOOS); err != nil {
		return "", err
	}
	full := filepath.Join(p.base, filepath.FromSlash(k))
	rel, err := filepath.Rel(p.base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("local: key %q escapes base path", key)
	}
	if err := p.contain(full); err != nil {
		return "", err
	}
	return full, nil
}

// resolveObject seperti resolve, tetapi menolak nama internal pada segmen terakhir.
func (p *Provider) resolveObject(key string) (string, error) {
	if isHidden(path.Base(key)) {
		return "", fmt.Errorf("%w: reserved name %q", storage.ErrInvalidKey, key)
	}
	return p.resolve(key)
}

func notFound(key string) error { return fmt.Errorf("%w: %s", storage.ErrNotFound, key) }

func (p *Provider) Test(ctx context.Context) error {
	if err := os.MkdirAll(p.base, dirPerm); err != nil {
		return fmt.Errorf("create base path: %w", err)
	}
	f, err := os.CreateTemp(p.base, probePrefix+"*")
	if err != nil {
		return fmt.Errorf("base path is not writable: %w", err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// syncDir melakukan fsync direktori (best-effort) agar rename tahan crash; dilewati di Windows.
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	full, err := p.resolveObject(key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	if err := p.contain(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(full)+".*"+partialSuffix)
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(filePerm); err != nil && runtime.GOOS != "windows" {
		return fail(err)
	}
	src := storage.CtxReader(ctx, r)
	if size >= 0 {
		src = io.LimitReader(src, size+1)
	}
	n, err := io.Copy(f, src)
	if err != nil {
		return fail(err)
	}
	if size >= 0 && n != size {
		if n > size {
			return fail(fmt.Errorf("local: size mismatch: body exceeds expected %d bytes", size))
		}
		return fail(fmt.Errorf("local: size mismatch: wrote %d bytes, expected %d", n, size))
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	unlock := p.lockFinal(full)
	err = renameReplace(tmp, full)
	unlock()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	full, err := p.resolveObject(key)
	if errors.Is(err, errDangling) {
		return storage.Object{}, notFound(key)
	}
	if err != nil {
		return storage.Object{}, err
	}
	st, err := os.Stat(full)
	if isNotExist(err) || (err == nil && st.IsDir()) {
		return storage.Object{}, notFound(key)
	}
	if err != nil {
		return storage.Object{}, err
	}
	return storage.Object{Key: key, Size: st.Size(), ModTime: st.ModTime()}, nil
}

// Open membuka objek untuk dibaca (download). Pengecekan path sama seperti Stat: key tidak bisa keluar dari base
// dan tidak lewat symlink yang keluar. Objek tidak ada atau direktori → storage.ErrNotFound. Pemanggil menutup file.
func (p *Provider) Open(ctx context.Context, key string) (*os.File, error) {
	full, err := p.resolveObject(key)
	if errors.Is(err, errDangling) {
		return nil, notFound(key)
	}
	if err != nil {
		return nil, err
	}
	f, err := os.Open(full)
	if isNotExist(err) {
		return nil, notFound(key)
	}
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, notFound(key)
	}
	return f, nil
}

// Delete menghapus satu objek (idempoten). Direktori ditolak; direktori induk yang menjadi kosong
// dipangkas (best-effort) sampai, tetapi tidak termasuk, base.
func (p *Provider) Delete(ctx context.Context, key string) error {
	full, err := p.resolveObject(key)
	if err != nil {
		return err
	}
	st, err := os.Lstat(full)
	if isNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%w: %q is a directory", storage.ErrInvalidKey, key)
	}
	if err := os.Remove(full); err != nil && !isNotExist(err) {
		return err
	}
	for dir := filepath.Dir(full); dir != p.base && strings.HasPrefix(dir, p.base+string(filepath.Separator)); dir = filepath.Dir(dir) {
		// jangan pernah menghapus symlink direktori (os.Remove akan melepas link-nya)
		if ds, err := os.Lstat(dir); err != nil || !ds.IsDir() {
			break
		}
		if os.Remove(dir) != nil { // gagal bila tidak kosong
			break
		}
	}
	return nil
}

// List mengembalikan objek di bawah prefix. Prefix berbasis direktori (bukan prefix string):
// "a/b" mendaftar isi direktori a/b secara rekursif, bukan "a/bc.zip". Prefix kosong mendaftar semuanya.
// Bila gagal, hasil nil dikembalikan bersama error.
func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	root := p.base
	if pre != "" {
		if root, err = p.resolve(pre); err != nil {
			if errors.Is(err, errDangling) {
				return nil, nil
			}
			return nil, err
		}
	} else if err := p.contain(root); err != nil {
		return nil, err
	}
	// WalkDir tidak mengikuti symlink pada root, jadi telusuri root yang sudah di-resolve.
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []storage.Object
	err = filepath.WalkDir(resolved, func(wp string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if werr != nil {
			if isNotExist(werr) {
				return nil
			}
			return werr
		}
		if d.IsDir() || !d.Type().IsRegular() || isHidden(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if isNotExist(err) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(resolved, wp)
		if err != nil {
			return err
		}
		key := pre
		if rel != "." {
			key = path.Join(pre, filepath.ToSlash(rel))
		}
		out = append(out, storage.Object{Key: key, Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
