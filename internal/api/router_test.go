package api

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/events"
	"vaultory/internal/executions"
)

type testEnv struct {
	srv  *httptest.Server
	db   *sql.DB
	pool *fakePool
	hub  *events.Hub
	// execs: store eksekusi yang sama dengan yang dipakai router (hanya newFullEnv).
	execs *executions.Store
	// jobChanges menghitung jobs.Store.OnChange (hanya newFullEnv).
	jobChanges atomic.Int64
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	svc := auth.NewService(auth.NewStore(dbtest.New(t)), auth.NewLimiter(5, time.Minute), time.Hour)
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Version: "test"}))
	t.Cleanup(srv.Close)
	return &testEnv{srv: srv}
}

type resp struct {
	Code    int
	Body    map[string]any
	Raw     string // body mentah, untuk pengecekan kebocoran / substring
	Cookies []*http.Cookie
}

func (e *testEnv) do(t *testing.T, method, path, body string, csrf bool, cookies ...*http.Cookie) resp {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if csrf {
		req.Header.Set("X-Vaultory-CSRF", "1")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	json.Unmarshal(raw, &m)
	return resp{Code: res.StatusCode, Body: m, Raw: string(raw), Cookies: res.Cookies()}
}

func sessionCookie(r resp) *http.Cookie {
	for _, c := range r.Cookies {
		if c.Name == "vaultory_session" {
			return c
		}
	}
	return nil
}

func errCode(r resp) string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func TestHealthIsPublic(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "GET", "/api/v1/health", "", false)
	if r.Code != 200 {
		t.Fatalf("code %d", r.Code)
	}
	data := r.Body["data"].(map[string]any)
	if data["status"] != "ok" || data["version"] != "test" {
		t.Fatalf("data %v", data)
	}
	if r.Body["request_id"] == "" || r.Body["request_id"] == nil {
		t.Fatal("request_id missing")
	}
}

func TestAuthStatusReportsSetupRequired(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "GET", "/api/v1/auth/status", "", false)
	if r.Body["data"].(map[string]any)["setup_required"] != true {
		t.Fatalf("body %v", r.Body)
	}
}

func TestCSRFHeaderRequiredForWrites(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, false)
	if r.Code != 403 || errCode(r) != "csrf" {
		t.Fatalf("code %d err %q", r.Code, errCode(r))
	}
}

func TestSetupLoginMeLogoutFlow(t *testing.T) {
	e := newEnv(t)

	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)
	if r.Code != 200 {
		t.Fatalf("setup code %d body %v", r.Code, r.Body)
	}
	c := sessionCookie(r)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie flags wrong: %+v", c)
	}

	if r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"x-admin","password":"a-long-password"}`, true); r.Code != 409 {
		t.Fatalf("second setup code %d", r.Code)
	}

	if r := e.do(t, "GET", "/api/v1/auth/me", "", false); r.Code != 401 {
		t.Fatalf("me without cookie: %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/auth/me", "", false, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["username"] != "admin" {
		t.Fatalf("me: %d %v", r.Code, r.Body)
	}

	if r := e.do(t, "POST", "/api/v1/auth/logout", "", true, c); r.Code != 200 {
		t.Fatalf("logout: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/auth/me", "", false, c); r.Code != 401 {
		t.Fatalf("me after logout: %d", r.Code)
	}
}

func TestLoginErrors(t *testing.T) {
	e := newEnv(t)
	e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)

	if r := e.do(t, "POST", "/api/v1/auth/login", `{"username":"admin","password":"nope-nope-nope"}`, true); r.Code != 401 {
		t.Errorf("wrong password: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/auth/login", `{"username":"admin","password":"a-long-password"}`, true); r.Code != 200 || sessionCookie(r) == nil {
		t.Errorf("good login: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/auth/login", `{bad json`, true); r.Code != 400 {
		t.Errorf("bad json: %d", r.Code)
	}
}

func TestSetupValidationReturns422(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"short"}`, true)
	if r.Code != 422 {
		t.Fatalf("code %d", r.Code)
	}
}
