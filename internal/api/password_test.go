package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
)

func TestMustChangePasswordBlocksOtherEndpoints(t *testing.T) {
	svc := auth.NewService(auth.NewStore(dbtest.New(t)), auth.NewLimiter(5, time.Minute), time.Hour)
	_, tok, err := svc.Setup(t.Context(), "admin", auth.DefaultPassword)
	if err != nil {
		t.Fatal(err)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	req := func() *http.Request {
		r := httptest.NewRequest("GET", "/x", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
		return r
	}

	w := httptest.NewRecorder()
	requireAuth(svc)(ok).ServeHTTP(w, req())
	if w.Code != 403 {
		t.Fatalf("protected route: code %d, want 403", w.Code)
	}
	w = httptest.NewRecorder()
	requireAuth(svc, true)(ok).ServeHTTP(w, req())
	if w.Code != 200 {
		t.Fatalf("allowed route: code %d, want 200", w.Code)
	}
}

func TestChangePasswordEndpoint(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"password-dev-123"}`, true)
	c := sessionCookie(r)
	if m := e.do(t, "GET", "/api/v1/auth/me", "", false, c); m.Body["data"].(map[string]any)["must_change_password"] != true {
		t.Fatalf("me: %v", m.Body)
	}

	if r := e.do(t, "POST", "/api/v1/auth/change-password", `{"current_password":"wrong-password","new_password":"brand-new-password"}`, true, c); r.Code != 422 || errCode(r) != "invalid_current_password" {
		t.Fatalf("wrong current: %d %q", r.Code, errCode(r))
	}
	if r := e.do(t, "POST", "/api/v1/auth/change-password", `{"current_password":"password-dev-123","new_password":"short"}`, true, c); r.Code != 422 {
		t.Fatalf("short: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/auth/change-password", `{"current_password":"password-dev-123","new_password":"brand-new-password"}`, true); r.Code != 401 {
		t.Fatalf("no cookie: %d", r.Code)
	}
	r = e.do(t, "POST", "/api/v1/auth/change-password", `{"current_password":"password-dev-123","new_password":"brand-new-password"}`, true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["must_change_password"] != false {
		t.Fatalf("change: %d %v", r.Code, r.Body)
	}
	if m := e.do(t, "GET", "/api/v1/auth/me", "", false, c); m.Body["data"].(map[string]any)["must_change_password"] != false {
		t.Fatalf("me after: %v", m.Body)
	}
}
