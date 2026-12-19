package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func spaFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<html>app</html>")},
		"assets/app-1.js":      {Data: []byte("console.log(1)")},
		"assets/app-1.css":     {Data: []byte("body{}")},
		"assets/font-1.woff2":  {Data: []byte("wOF2")},
		"favicon.svg":          {Data: []byte("<svg/>")},
		".gitkeep":             {Data: nil},
		"assets/.hidden":       {Data: []byte("secret")},
		"nested/dir/file.json": {Data: []byte(`{}`)},
	}
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	return do(h, "GET", path)
}

func do(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestSPAServesAssetsAndFallsBackToIndex(t *testing.T) {
	h := spaHandler(spaFS())
	if r := get(h, "/assets/app-1.js"); r.Code != 200 || r.Body.String() != "console.log(1)" {
		t.Fatalf("asset: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/some/client/route"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("fallback: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("root: %d", r.Code)
	}
	// Redirect OAuth Google Drive: query string tidak boleh mengganggu penyajian index.
	if r := get(h, "/?gdrive=ok"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("root with query: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/index.html"); r.Code != 200 || r.Body.String() != "<html>app</html>" {
		t.Fatalf("index.html: %d %q", r.Code, r.Body.String())
	}
}

func TestSPAContentTypes(t *testing.T) {
	h := spaHandler(spaFS())
	cases := map[string]string{
		"/":                    "text/html; charset=utf-8",
		"/assets/app-1.js":     "text/javascript; charset=utf-8",
		"/assets/app-1.css":    "text/css; charset=utf-8",
		"/assets/font-1.woff2": "font/woff2",
		"/favicon.svg":         "image/svg+xml",
	}
	for p, want := range cases {
		if ct := get(h, p).Header().Get("Content-Type"); ct != want {
			t.Errorf("%s content-type = %q, want %q", p, ct, want)
		}
	}
}

func TestSPACachePolicy(t *testing.T) {
	h := spaHandler(spaFS())
	if cc := get(h, "/assets/app-1.js").Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("hashed asset cache = %q", cc)
	}
	if cc := get(h, "/").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("index cache = %q", cc)
	}
	if cc := get(h, "/favicon.svg").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("non-hashed file cache = %q", cc)
	}
}

func TestSPASecurityHeaders(t *testing.T) {
	h := spaHandler(spaFS())
	for _, p := range []string{"/", "/assets/app-1.js", "/client/route"} {
		hd := get(h, p).Header()
		if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("X-Frame-Options") != "DENY" ||
			hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s missing security headers: %v", p, hd)
		}
		csp := hd.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s CSP %q lacks %q", p, csp, want)
			}
		}
	}
}

func TestSPAMissingAssetIs404NotIndex(t *testing.T) {
	h := spaHandler(spaFS())
	for _, p := range []string{"/assets/missing.js", "/assets/nope", "/robots.txt"} {
		if r := get(h, p); r.Code != 404 || strings.Contains(r.Body.String(), "<html>app</html>") {
			t.Fatalf("%s must be 404, got %d %q", p, r.Code, r.Body.String())
		}
	}
}

func TestSPANoDotfilesOrDirectoryListing(t *testing.T) {
	h := spaHandler(spaFS())
	for _, p := range []string{"/.gitkeep", "/assets/.hidden"} {
		if r := get(h, p); r.Code != 404 {
			t.Fatalf("%s: dotfile served: %d %q", p, r.Code, r.Body.String())
		}
	}
	// Direktori tidak pernah di-listing: berakhir sebagai index (rute klien) atau 404, bukan daftar file.
	for _, p := range []string{"/assets/", "/assets", "/nested/dir/"} {
		r := get(h, p)
		if strings.Contains(r.Body.String(), "app-1.js") || strings.Contains(r.Body.String(), "file.json") {
			t.Fatalf("%s: directory listing leaked: %d %q", p, r.Code, r.Body.String())
		}
	}
}

func TestSPAPathTraversal(t *testing.T) {
	h := spaHandler(spaFS())
	for _, p := range []string{"/../../etc/passwd", "/assets/../../go.mod", "/%2e%2e/%2e%2e/etc/passwd", "/assets/..%2f..%2fgo.mod", `/..\..\go.mod`} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.URL.Path = p
		h.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code == 200 && body != "<html>app</html>" {
			t.Fatalf("%s: unexpected body %q", p, body)
		}
		if strings.Contains(body, "module ") || strings.Contains(body, "root:") {
			t.Fatalf("%s: traversal leaked file: %q", p, body)
		}
	}
}

func TestSPAHeadAndMethods(t *testing.T) {
	h := spaHandler(spaFS())
	if r := do(h, "HEAD", "/"); r.Code != 200 || r.Body.Len() != 0 || r.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("HEAD /: %d len=%d ct=%q", r.Code, r.Body.Len(), r.Header().Get("Content-Type"))
	}
	if r := do(h, "HEAD", "/assets/app-1.js"); r.Code != 200 || r.Body.Len() != 0 {
		t.Fatalf("HEAD asset: %d len=%d", r.Code, r.Body.Len())
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		r := do(h, m, "/")
		if r.Code != http.StatusMethodNotAllowed || r.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s /: %d allow=%q", m, r.Code, r.Header().Get("Allow"))
		}
	}
}

func TestSPAAPIPathNeverFallsBack(t *testing.T) {
	h := spaHandler(spaFS())
	for _, p := range []string{"/api", "/api/", "/api/v1/nope", "//api/v1/nope", "/x/../api/v1/nope"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.URL.Path = p
		h.ServeHTTP(rec, req)
		if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %q %q", p, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
}

func TestSPAPlaceholderWhenFrontendNotBuilt(t *testing.T) {
	h := spaHandler(fstest.MapFS{".gitkeep": {Data: nil}})
	r := get(h, "/")
	if r.Code != 200 || r.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(r.Body.String(), "frontend has not been built") {
		t.Fatalf("placeholder: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "/assets/app.js"); r.Code != 404 {
		t.Fatalf("asset without build: %d", r.Code)
	}
}

func TestAPIUnknownPathStaysJSON404(t *testing.T) {
	r := NewRouter(Deps{Auth: nil, Version: "x", SPA: spaHandler(spaFS())})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/nope", nil))
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("api 404 must stay JSON: %d %s", rec.Code, body)
	}
}

func TestRouterServesSPAOutsideAPI(t *testing.T) {
	r := NewRouter(Deps{Auth: nil, Version: "x", SPA: spaHandler(spaFS())})
	for _, p := range []string{"/", "/?gdrive=error&message=x", "/assets/app-1.js"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s via router: %d %q", p, rec.Code, rec.Body.String())
		}
	}
	// /api/v1/health tetap ditangani API, bukan SPA.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/health", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("health: %d %q", rec.Code, rec.Body.String())
	}
	// Mutasi pada path SPA tidak butuh CSRF/auth, tetapi ditolak 405.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST / via router: %d", rec.Code)
	}
}

func TestRouterWithoutSPAKeepsJSON404(t *testing.T) {
	r := NewRouter(Deps{Auth: nil, Version: "x"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("no SPA: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
