// Package local menyimpan artifact di filesystem lokal.
package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"vaultory/internal/storage"
)

type Config struct {
	BasePath string `json:"base_path"`
}

type Provider struct{ base string }

// reservedWin adalah nama device Windows yang tidak boleh dipakai sebagai segmen (dengan/tanpa ekstensi).
func reservedWin(seg string) bool {
	name := seg
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(strings.TrimRight(name, " "))
	switch name {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(name) == 4 && (strings.HasPrefix(name, "COM") || strings.HasPrefix(name, "LPT")) && name[3] >= '1' && name[3] <= '9' {
		return true
	}
	return false
}

// checkSegments menolak segmen yang berbahaya di Windows: ':' (ADS/drive), nama device, titik/spasi di ujung.
func checkSegments(k string) error {
	if runtime.GOOS != "windows" {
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

// contain memastikan path (setelah resolusi symlink pada bagian yang sudah ada) tetap di dalam base.
// Catatan: ada celah TOCTOU kecil bila proses lain dengan hak tulis ke base mengganti symlink
// di antara pengecekan dan pemakaian; base diasumsikan hanya ditulis oleh Vaultory.
func (p *Provider) contain(full string) error {
	evalBase, err := filepath.EvalSymlinks(p.base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // base belum ada: belum ada symlink yang bisa dilewati
		}
		return err
	}
	cur := full
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return fmt.Errorf("local: cannot resolve %q: %w", cur, err) // mis. symlink menggantung
			}
			rel, err := filepath.Rel(evalBase, resolved)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("local: path escapes base path via symlink")
			}
			return nil
		} else if !errors.Is(err, fs.ErrNotExist) {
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
	if err := checkSegments(k); err != nil {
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

func (p *Provider) Test(ctx context.Context) error {
	if err := os.MkdirAll(p.base, 0o755); err != nil {
		return fmt.Errorf("create base path: %w", err)
	}
	f, err := os.CreateTemp(p.base, ".vaultory-probe-*")
	if err != nil {
		return fmt.Errorf("base path is not writable: %w", err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func (p *Provider) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	full, err := p.resolve(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".partial"
	if err := p.contain(tmp); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	n, err := io.Copy(f, storage.CtxReader(ctx, r))
	if err != nil {
		return fail(err)
	}
	if size >= 0 && n != size {
		return fail(fmt.Errorf("local: wrote %d bytes, expected %d", n, size))
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, full); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (p *Provider) Stat(ctx context.Context, key string) (storage.Object, error) {
	full, err := p.resolve(key)
	if err != nil {
		return storage.Object{}, err
	}
	st, err := os.Stat(full)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && st.IsDir()) {
		return storage.Object{}, storage.ErrNotFound
	}
	if err != nil {
		return storage.Object{}, err
	}
	return storage.Object{Key: key, Size: st.Size(), ModTime: st.ModTime()}, nil
}

func (p *Provider) Delete(ctx context.Context, key string) error {
	full, err := p.resolve(key)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (p *Provider) List(ctx context.Context, prefix string) ([]storage.Object, error) {
	pre, err := storage.CleanPrefix(prefix)
	if err != nil {
		return nil, err
	}
	root := p.base
	if pre != "" {
		if root, err = p.resolve(pre); err != nil {
			return nil, err
		}
	} else if err := p.contain(root); err != nil {
		return nil, err
	}
	var out []storage.Object
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if errors.Is(werr, fs.ErrNotExist) {
				return nil
			}
			return werr
		}
		if d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(d.Name(), ".partial") || strings.HasPrefix(d.Name(), ".vaultory-probe-") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(p.base, path)
		out = append(out, storage.Object{Key: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, err
}
