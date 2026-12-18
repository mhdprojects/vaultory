// Package archive menulis artifact ZIP secara streaming.
package archive

import (
	"archive/zip"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Writer menulis ZIP ke file .partial. Tidak aman dipakai dari banyak goroutine.
// Setelah NewEntry/AddFile mengembalikan error, caller harus memanggil Abort.
type Writer struct {
	final, partial string
	f              *os.File
	zw             *zip.Writer
	method         uint16
	files, bytes   int64
	done           bool
	closeErr       error
}

// Create membuat <path>.partial; file final baru muncul setelah Close berhasil.
// level 0 = Store (tanpa kompresi), 1..9 = Deflate.
func Create(finalPath string, level int) (*Writer, error) {
	if level < 0 || level > 9 {
		return nil, fmt.Errorf("zip level must be between 0 and 9, got %d", level)
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
		return nil, err
	}
	partial := finalPath + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	zw := zip.NewWriter(f)
	w := &Writer{final: finalPath, partial: partial, f: f, zw: zw, method: zip.Store}
	if level > 0 {
		w.method = zip.Deflate
		zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(out, level)
		})
	}
	return w, nil
}

// ErrUnsafeName dikembalikan untuk nama entry yang tidak aman (traversal, absolut, backslash, drive letter).
var ErrUnsafeName = errors.New("unsafe archive entry name")

func hasDriveLetter(name string) bool {
	if len(name) < 2 || name[1] != ':' {
		return false
	}
	c := name[0] | 0x20
	return c >= 'a' && c <= 'z'
}

// validateName: ':' di tengah nama diperbolehkan (valid di Linux); drive letter di awal ditolak.
func validateName(name string) error {
	clean := path.Clean(name)
	if name == "" || clean != name || clean == "." || clean == ".." ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") ||
		strings.Contains(name, `\`) || hasDriveLetter(name) {
		return fmt.Errorf("%w %q", ErrUnsafeName, name)
	}
	return nil
}

type EntryWriter struct {
	parent *Writer
	w      io.Writer
	n      int64
}

func (e *EntryWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	e.n += int64(n)
	e.parent.bytes += int64(n)
	return n, err
}

// N jumlah byte yang sudah ditulis ke entry ini (sebelum kompresi).
func (e *EntryWriter) N() int64 { return e.n }

// NewEntry membuka entry baru; tulis isinya lewat EntryWriter. Entry sebelumnya otomatis ditutup.
func (w *Writer) NewEntry(name string) (*EntryWriter, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	hdr := &zip.FileHeader{Name: name, Method: w.method, Modified: time.Now()}
	hdr.SetMode(0o600)
	zw, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return nil, err
	}
	w.files++
	return &EntryWriter{parent: w, w: zw}, nil
}

// ErrSourceOpen dikembalikan bila file sumber tidak bisa dibuka (izin, terkunci, hilang).
// Belum ada entry yang dibuat saat error ini muncul, sehingga Writer tetap bisa dipakai.
var ErrSourceOpen = errors.New("cannot open source file")

// AddFile menyalin file dari disk (streaming) dengan mode dan mtime aslinya.
func (w *Writer) AddFile(name, srcPath string, info fs.FileInfo) error {
	return w.AddFileContext(context.Background(), name, srcPath, info)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// AddFileContext seperti AddFile, tetapi penyalinan berhenti saat ctx dibatalkan.
func (w *Writer) AddFileContext(ctx context.Context, name, srcPath string, info fs.FileInfo) error {
	if err := validateName(name); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("archive: %q is not a regular file", srcPath)
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = name
	hdr.Method = w.method
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSourceOpen, err)
	}
	defer src.Close()
	zw, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	w.files++
	n, err := io.Copy(zw, ctxReader{ctx, src})
	w.bytes += n
	return err
}

func (w *Writer) Files() int64 { return w.files }
func (w *Writer) Bytes() int64 { return w.bytes }

// Close menyelesaikan ZIP lalu me-rename .partial menjadi file final.
// Pemanggilan berulang mengembalikan hasil Close pertama; setelah Abort selalu error.
func (w *Writer) Close() error {
	if w.done {
		return w.closeErr
	}
	w.done = true
	w.closeErr = w.finish()
	return w.closeErr
}

func (w *Writer) finish() error {
	if err := w.zw.Close(); err != nil {
		w.f.Close()
		os.Remove(w.partial)
		return err
	}
	if err := w.f.Sync(); err != nil {
		w.f.Close()
		os.Remove(w.partial)
		return err
	}
	if err := w.f.Close(); err != nil {
		os.Remove(w.partial)
		return err
	}
	if err := os.Rename(w.partial, w.final); err != nil {
		os.Remove(w.partial)
		return err
	}
	return nil
}

// Abort membuang hasil parsial. Aman dipanggil berulang; no-op setelah Close.
func (w *Writer) Abort() {
	if w.done {
		return
	}
	w.done = true
	w.closeErr = errors.New("archive: writer aborted")
	w.zw.Close()
	w.f.Close()
	os.Remove(w.partial)
}

// Validate memastikan ZIP bisa dibuka, tidak kosong, nama entry aman, dan data setiap entry utuh (CRC/ukuran). Mengembalikan jumlah entry.
func Validate(zipPath string) (int, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, fmt.Errorf("artifact is not a readable zip: %w", err)
	}
	defer r.Close()
	if len(r.File) == 0 {
		return 0, errors.New("artifact zip has no entries")
	}
	for _, f := range r.File {
		if err := validateName(f.Name); err != nil {
			return 0, err
		}
		rc, err := f.Open()
		if err != nil {
			return 0, fmt.Errorf("open entry %q: %w", f.Name, err)
		}
		n, err := io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return 0, fmt.Errorf("read entry %q: %w", f.Name, err)
		}
		if uint64(n) != f.UncompressedSize64 {
			return 0, fmt.Errorf("entry %q: read %d bytes, expected %d", f.Name, n, f.UncompressedSize64)
		}
	}
	return len(r.File), nil
}

func SHA256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
