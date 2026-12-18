// Package storage mendefinisikan kontrak provider penyimpanan tujuan backup.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrNotFound = errors.New("storage: object not found")

type Object struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// Provider adalah satu akun tujuan. Semua key memakai "/" dan relatif terhadap akar akun.
type Provider interface {
	Test(ctx context.Context) error
	Upload(ctx context.Context, key string, r io.Reader, size int64) error
	Stat(ctx context.Context, key string) (Object, error) // ErrNotFound bila tidak ada
	Delete(ctx context.Context, key string) error         // idempoten
	List(ctx context.Context, prefix string) ([]Object, error)
}

// Secrets menampung semua kemungkinan rahasia akun; tiap provider hanya memakai sebagian.
type Secrets struct {
	Password     string `json:"password,omitempty"`
	PrivateKey   string `json:"private_key,omitempty"`
	Passphrase   string `json:"passphrase,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccessKey    string `json:"access_key,omitempty"`
	SecretKey    string `json:"secret_key,omitempty"`
}

func (s Secrets) IsEmpty() bool { return s == Secrets{} }

// redacted merender nama field dengan "[REDACTED]" bila terisi, "<empty>" bila kosong. Tidak pernah memuat nilai.
func (s Secrets) redacted() string {
	var b strings.Builder
	b.WriteString("Secrets{")
	for i, f := range []struct{ name, val string }{
		{"Password", s.Password}, {"PrivateKey", s.PrivateKey}, {"Passphrase", s.Passphrase},
		{"ClientSecret", s.ClientSecret}, {"RefreshToken", s.RefreshToken},
		{"AccessKey", s.AccessKey}, {"SecretKey", s.SecretKey},
	} {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(f.name + ":")
		if f.val != "" {
			b.WriteString("[REDACTED]")
		} else {
			b.WriteString("<empty>")
		}
	}
	b.WriteString("}")
	return b.String()
}

// String, GoString, dan LogValue memastikan %v, %+v, %#v, dan slog tidak pernah mencetak rahasia.
func (s Secrets) String() string       { return s.redacted() }
func (s Secrets) GoString() string     { return s.redacted() }
func (s Secrets) LogValue() slog.Value { return slog.StringValue(s.redacted()) }

// Merge: field tak-kosong pada in menimpa; field kosong dipertahankan (dipakai saat update akun).
func (s Secrets) Merge(in Secrets) Secrets {
	pick := func(old, new string) string {
		if new != "" {
			return new
		}
		return old
	}
	return Secrets{
		Password:     pick(s.Password, in.Password),
		PrivateKey:   pick(s.PrivateKey, in.PrivateKey),
		Passphrase:   pick(s.Passphrase, in.Passphrase),
		ClientSecret: pick(s.ClientSecret, in.ClientSecret),
		RefreshToken: pick(s.RefreshToken, in.RefreshToken),
		AccessKey:    pick(s.AccessKey, in.AccessKey),
		SecretKey:    pick(s.SecretKey, in.SecretKey),
	}
}

// Set mengembalikan nama field rahasia yang terisi (untuk UI; nilainya tidak pernah dikirim).
func (s Secrets) Set() map[string]bool {
	m := map[string]bool{}
	for k, v := range map[string]string{
		"password": s.Password, "private_key": s.PrivateKey, "passphrase": s.Passphrase,
		"client_secret": s.ClientSecret, "refresh_token": s.RefreshToken,
		"access_key": s.AccessKey, "secret_key": s.SecretKey,
	} {
		if v != "" {
			m[k] = true
		}
	}
	return m
}

// HostKeyError dikembalikan SFTP saat host key belum dikonfirmasi atau berubah.
type HostKeyError struct {
	Fingerprint string
	Mismatch    bool
}

func (e *HostKeyError) Error() string {
	if e.Mismatch {
		return fmt.Sprintf("host key changed: server presented %s", e.Fingerprint)
	}
	return fmt.Sprintf("host key not trusted yet: server presented %s", e.Fingerprint)
}

// ErrInvalidKey dibungkus oleh semua error validasi key/prefix (errors.Is).
var ErrInvalidKey = errors.New("storage: invalid key")

const (
	maxKeyLen     = 1024
	maxSegmentLen = 255
)

// CleanKey menolak key kosong, absolut, bertraversal, ber-backslash, tidak ter-normalisasi,
// mengandung karakter kontrol (byte < 0x20, 0x7f; termasuk CR/LF dan NUL), UTF-8 tidak valid,
// lebih dari 1024 byte, atau segmen lebih dari 255 byte. Semua error membungkus ErrInvalidKey.
//
// Catatan keamanan: CleanKey sengaja tidak menolak ':' (mis. "dir/file:1.zip"). Provider yang
// menulis ke filesystem lokal harus tambahan menolak ':' di Windows (drive letter / alternate
// data stream) dan memverifikasi bahwa path hasil join tetap berada di dalam akar.
func CleanKey(key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("%w: empty", ErrInvalidKey)
	}
	if len(key) > maxKeyLen {
		return "", fmt.Errorf("%w: longer than %d bytes", ErrInvalidKey, maxKeyLen)
	}
	if !utf8.ValidString(key) {
		return "", fmt.Errorf("%w: not valid UTF-8", ErrInvalidKey)
	}
	for i := 0; i < len(key); i++ {
		if c := key[i]; c < 0x20 || c == 0x7f {
			return "", fmt.Errorf("%w: control character at offset %d", ErrInvalidKey, i)
		}
	}
	if strings.Contains(key, "\\") {
		return "", fmt.Errorf("%w: backslash not allowed", ErrInvalidKey)
	}
	clean := path.Clean(key)
	if clean != key || clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q is not a clean relative path", ErrInvalidKey, key)
	}
	for _, seg := range strings.Split(clean, "/") {
		if len(seg) > maxSegmentLen {
			return "", fmt.Errorf("%w: segment longer than %d bytes", ErrInvalidKey, maxSegmentLen)
		}
	}
	return clean, nil
}

// CleanPrefix seperti CleanKey tetapi boleh kosong dan membuang "/" di ujung.
func CleanPrefix(prefix string) (string, error) {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		return "", nil
	}
	return CleanKey(prefix)
}

// JoinKey menggabungkan bagian key, mengabaikan bagian kosong dan "/" di tepi.
// Hasilnya belum divalidasi: pemanggil wajib menjalankan CleanKey pada hasilnya.
func JoinKey(parts ...string) string {
	var segs []string
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			segs = append(segs, p)
		}
	}
	return path.Join(segs...)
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

// CtxReader membuat io.Copy/upload berhenti segera setelah ctx dibatalkan.
func CtxReader(ctx context.Context, r io.Reader) io.Reader { return ctxReader{ctx: ctx, r: r} }
