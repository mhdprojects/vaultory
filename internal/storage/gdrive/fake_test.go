package gdrive

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"vaultory/internal/storage"
)

type fakeFile struct {
	id, name, parent, mime string
	data                   []byte
	seq                    int
	mod                    time.Time
	trashed                bool
}

type session struct {
	meta struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	data []byte
}

// fakeDrive adalah server Drive v3 minimal di memori + endpoint token OAuth.
type fakeDrive struct {
	t   *testing.T
	api *httptest.Server
	tok *httptest.Server

	mu       sync.Mutex
	files    map[string]*fakeFile
	sessions map[string]*session
	seq      int
	qs       []string // seluruh query q yang diterima
	tokenHit int
	tokens   []url.Values

	pageCap        int   // jumlah maksimum item per halaman (0 = 200)
	sizeDelta      int64 // ditambahkan ke size yang dilaporkan saat create (simulasi korupsi)
	failPatch      bool  // rename (PATCH) dijawab 500
	failPatchName  string
	onChunk        func(n int)
	chunks         int
	refreshOK      string // refresh token yang diterima
	createdNames   []string
	afterEmptyList func()        // dipanggil (di bawah f.mu) setelah list folder yang hasilnya kosong
	listDelay      time.Duration // jeda di list, melebarkan jendela find-then-create
}

func newFakeDrive(t *testing.T) *fakeDrive {
	f := &fakeDrive{t: t, files: map[string]*fakeFile{}, sessions: map[string]*session{}, refreshOK: "REFRESH-SECRET"}
	f.api = httptest.NewServer(http.HandlerFunc(f.serveAPI))
	f.tok = httptest.NewServer(http.HandlerFunc(f.serveToken))
	t.Cleanup(func() { f.api.Close(); f.tok.Close() })
	return f
}

func (f *fakeDrive) provider(t *testing.T) *Provider {
	p, err := New(Config{ClientID: "cid"}, storage.Secrets{ClientSecret: "CLIENT-SECRET", RefreshToken: "REFRESH-SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	p.apiEndpoint = f.api.URL + "/drive/v3/"
	p.tokenURL = f.tok.URL + "/token"
	p.chunkSize = 256 << 10
	return p
}

func (f *fakeDrive) serveToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenHit++
	_ = r.ParseForm()
	f.tokens = append(f.tokens, r.PostForm)
	w.Header().Set("Content-Type", "application/json")
	if r.PostForm.Get("client_secret") != "CLIENT-SECRET" {
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"invalid_client","error_description":"bad REFRESH-SECRET CLIENT-SECRET"}`)
		return
	}
	resp := `{"access_token":"AT-1","token_type":"Bearer","expires_in":3600`
	switch r.PostForm.Get("grant_type") {
	case "refresh_token":
		if r.PostForm.Get("refresh_token") != f.refreshOK {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"token REFRESH-SECRET revoked"}`)
			return
		}
	case "authorization_code":
		if r.PostForm.Get("code") != "good-code" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		if r.PostForm.Get("code_verifier") != "" {
			resp += `,"refresh_token":"NEW-REFRESH"`
		}
	}
	fmt.Fprint(w, resp+`}`)
}

var (
	quoted  = `'((?:[^'\\]|\\.)*)'`
	reNamed = regexp.MustCompile(`^name = ` + quoted + ` and ` + quoted + ` in parents and trashed = false(?: and mimeType (!?=) ` + quoted + `)?$`)
	reList  = regexp.MustCompile(`^` + quoted + ` in parents and trashed = false$`)
	reUnesc = regexp.MustCompile(`\\(.)`)
)

func unesc(s string) string { return reUnesc.ReplaceAllString(s, "$1") }

func (f *fakeDrive) json(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeDrive) fileJSON(x *fakeFile, extra int64) map[string]any {
	m := map[string]any{"id": x.id, "name": x.name, "mimeType": x.mime, "modifiedTime": x.mod.Format(time.RFC3339), "trashed": x.trashed}
	if x.mime != folderMime {
		m["size"] = strconv.FormatInt(int64(len(x.data))+extra, 10)
	}
	return m
}

func (f *fakeDrive) add(name, parent, mt string, data []byte) *fakeFile {
	f.seq++
	x := &fakeFile{id: fmt.Sprintf("id%d", f.seq), name: name, parent: parent, mime: mt, data: data, seq: f.seq, mod: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.files[x.id] = x
	f.createdNames = append(f.createdNames, name)
	return x
}

// byName mengembalikan item bernama name di parent, urut pembuatan.
func (f *fakeDrive) byName(parent, name string) []*fakeFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakeFile
	for _, x := range f.files {
		if x.parent == parent && x.name == name {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

func (f *fakeDrive) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, x := range f.files {
		out = append(out, x.name)
	}
	sort.Strings(out)
	return out
}

func (f *fakeDrive) serveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer AT-1" {
		f.json(w, 401, map[string]any{"error": map[string]any{"code": 401, "message": "unauthorized"}})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/drive/v3/files":
		f.list(w, r)
	case r.Method == http.MethodPost && p == "/upload/drive/v3/files":
		if r.URL.Query().Get("uploadType") == "resumable" {
			f.resumableInit(w, r)
		} else {
			f.multipart(w, r)
		}
	case r.Method == http.MethodPost && p == "/drive/v3/files":
		var m struct {
			Name    string   `json:"name"`
			Mime    string   `json:"mimeType"`
			Parents []string `json:"parents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if par := firstOr(m.Parents); par != "root" {
			if _, ok := f.files[par]; !ok {
				f.json(w, 404, map[string]any{"error": map[string]any{"code": 404, "message": "parent not found"}})
				return
			}
		}
		x := f.add(m.Name, firstOr(m.Parents), m.Mime, nil)
		f.json(w, 200, f.fileJSON(x, 0))
	case (r.Method == http.MethodPut || r.Method == http.MethodPost) && strings.HasPrefix(p, "/upload/session/"):
		f.resumableChunk(w, r, strings.TrimPrefix(p, "/upload/session/"))
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/drive/v3/files/"):
		x, ok := f.files[strings.TrimPrefix(p, "/drive/v3/files/")]
		if !ok {
			f.json(w, 404, map[string]any{"error": map[string]any{"code": 404, "message": "not found"}})
			return
		}
		f.json(w, 200, f.fileJSON(x, 0))
	case r.Method == http.MethodPatch && strings.HasPrefix(p, "/drive/v3/files/"):
		id := strings.TrimPrefix(p, "/drive/v3/files/")
		x, ok := f.files[id]
		if !ok {
			f.json(w, 404, map[string]any{"error": map[string]any{"code": 404, "message": "not found"}})
			return
		}
		var m struct {
			Name    string `json:"name"`
			Trashed *bool  `json:"trashed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Trashed != nil {
			x.trashed = *m.Trashed
			f.json(w, 200, f.fileJSON(x, 0))
			return
		}
		if f.failPatch && (f.failPatchName == "" || m.Name == f.failPatchName) {
			f.failPatch = false // gagal sekali saja, agar pemulihan bisa berhasil
			f.json(w, 500, map[string]any{"error": map[string]any{"code": 500, "message": "boom"}})
			return
		}
		x.name = m.Name
		f.json(w, 200, f.fileJSON(x, 0))
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/drive/v3/files/"):
		id := strings.TrimPrefix(p, "/drive/v3/files/")
		if _, ok := f.files[id]; !ok {
			f.json(w, 404, map[string]any{"error": map[string]any{"code": 404, "message": "not found"}})
			return
		}
		delete(f.files, id)
		w.WriteHeader(204)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
		w.WriteHeader(500)
	}
}

func firstOr(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func (f *fakeDrive) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	f.qs = append(f.qs, q)
	var match func(x *fakeFile) bool
	if m := reNamed.FindStringSubmatch(q); m != nil {
		name, parent := unesc(m[1]), unesc(m[2])
		op, mt := m[3], unesc(m[4])
		match = func(x *fakeFile) bool {
			if x.name != name || x.parent != parent {
				return false
			}
			switch op {
			case "=":
				return x.mime == mt
			case "!=":
				return x.mime != mt
			}
			return true
		}
	} else if m := reList.FindStringSubmatch(q); m != nil {
		parent := unesc(m[1])
		match = func(x *fakeFile) bool { return x.parent == parent }
	} else {
		f.t.Errorf("malformed or injected q: %q", q)
		f.json(w, 400, map[string]any{"error": map[string]any{"code": 400, "message": "bad q"}})
		return
	}
	if f.listDelay > 0 {
		time.Sleep(f.listDelay)
	}
	var all []*fakeFile
	for _, x := range f.files {
		if !x.trashed && match(x) {
			all = append(all, x)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].seq < all[j].seq })
	if len(all) == 0 && f.afterEmptyList != nil {
		f.afterEmptyList()
	}
	pc := f.pageCap
	if pc == 0 {
		pc = 200
	}
	if ps, _ := strconv.Atoi(r.URL.Query().Get("pageSize")); ps > 0 && ps < pc {
		pc = ps
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
	end := start + pc
	resp := map[string]any{}
	if end < len(all) {
		resp["nextPageToken"] = strconv.Itoa(end)
	} else {
		end = len(all)
	}
	items := []map[string]any{}
	for _, x := range all[start:end] {
		items = append(items, f.fileJSON(x, 0))
	}
	resp["files"] = items
	f.json(w, 200, resp)
}

func (f *fakeDrive) multipart(w http.ResponseWriter, r *http.Request) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		f.t.Errorf("content type: %v", err)
		w.WriteHeader(400)
		return
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	p1, err := mr.NextPart()
	if err != nil {
		w.WriteHeader(400)
		return
	}
	var meta struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(p1).Decode(&meta)
	p2, err := mr.NextPart()
	if err != nil {
		w.WriteHeader(400)
		return
	}
	data, _ := io.ReadAll(p2)
	x := f.add(meta.Name, firstOr(meta.Parents), "application/octet-stream", data)
	f.json(w, 200, f.fileJSON(x, f.sizeDelta))
}

func (f *fakeDrive) resumableInit(w http.ResponseWriter, r *http.Request) {
	s := &session{}
	_ = json.NewDecoder(r.Body).Decode(&s.meta)
	id := strconv.Itoa(len(f.sessions) + 1)
	f.sessions[id] = s
	w.Header().Set("Location", f.api.URL+"/upload/session/"+id)
	w.WriteHeader(200)
}

var reRange = regexp.MustCompile(`^bytes (?:(\d+)-(\d+)|\*)/(\d+|\*)$`)

func (f *fakeDrive) resumableChunk(w http.ResponseWriter, r *http.Request, id string) {
	s, ok := f.sessions[id]
	if !ok {
		w.WriteHeader(404)
		return
	}
	m := reRange.FindStringSubmatch(r.Header.Get("Content-Range"))
	if m == nil {
		f.t.Errorf("bad content-range %q", r.Header.Get("Content-Range"))
		w.WriteHeader(400)
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.data = append(s.data, body...)
	f.chunks++
	if f.onChunk != nil {
		f.onChunk(f.chunks)
	}
	if m[3] != "*" {
		total, _ := strconv.Atoi(m[3])
		if len(s.data) == total {
			x := f.add(s.meta.Name, firstOr(s.meta.Parents), "application/octet-stream", s.data)
			delete(f.sessions, id)
			f.json(w, 200, f.fileJSON(x, f.sizeDelta))
			return
		}
	}
	w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.data)-1))
	w.Header().Set("X-Http-Status-Code-Override", "308")
	w.WriteHeader(200)
}
