package api

import (
	"bytes"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

// spaCSP: build Vite memuat skrip/stylesheet eksternal dari /assets (tanpa skrip inline). Gaya inline diizinkan
// karena komponen Radix/sonner menyisipkan elemen <style> saat runtime; skrip tetap hanya dari origin sendiri.
const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// placeholderIndex disajikan bila binary dibangun tanpa frontend (web/dist hanya berisi .gitkeep).
const placeholderIndex = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Vaultory</title></head>
<body><h1>Vaultory</h1>
<p>The web frontend has not been built into this binary. Run <code>npm run build</code> in <code>web/</code>
and rebuild the binary. The API is available under <code>/api/v1</code>.</p>
</body></html>
`

// Tipe konten eksplisit untuk ekstensi build Vite: mime.TypeByExtension di Windows membaca registry yang bisa
// salah (mis. .js → text/plain), sehingga modul ES akan ditolak browser karena nosniff.
var spaContentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".txt":         "text/plain; charset=utf-8",
}

func spaContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := spaContentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// NewSPA mengembalikan handler SPA untuk isi folder dist (root berisi index.html).
func NewSPA(files fs.FS) http.Handler { return spaHandler(files) }

// spaHandler menyajikan aset statis; path lain tanpa ekstensi jatuh ke index.html (routing sisi klien).
// Aset yang diminta tetapi tidak ada (mis. /assets/x.js) dijawab 404, bukan index.html. Path /api/* tidak
// pernah jatuh ke index (404 JSON), dotfile dan listing direktori tidak pernah disajikan, hanya GET/HEAD.
func spaHandler(files fs.FS) http.Handler {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		index = []byte(placeholderIndex)
	}
	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "api" || strings.HasPrefix(p, "api/") {
			writeError(w, r, http.StatusNotFound, "not_found", "resource not found")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", spaCSP)

		if p == "" || p == "index.html" {
			serveIndex(w, r)
			return
		}
		if strings.Contains(p, `\`) || strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
			http.NotFound(w, r)
			return
		}
		if serveFile(w, r, files, p) {
			return
		}
		// Aset ber-ekstensi atau apa pun di bawah assets/ yang tidak ada → 404 (jangan sajikan HTML sebagai JS).
		if path.Ext(p) != "" || p == "assets" || strings.HasPrefix(p, "assets/") {
			http.NotFound(w, r)
			return
		}
		serveIndex(w, r)
	})
}

// serveFile menyajikan file biasa (bukan direktori) dari files; false bila tidak ada.
func serveFile(w http.ResponseWriter, r *http.Request, files fs.FS, p string) bool {
	f, err := files.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		rs = bytes.NewReader(data)
	}
	if strings.HasPrefix(p, "assets/") {
		// Vite memberi hash konten pada nama file di assets/, jadi aman di-cache permanen.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Type", spaContentType(p))
	http.ServeContent(w, r, st.Name(), st.ModTime(), rs)
	return true
}
