package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/settings"
)

func TestSettingsEndpoints(t *testing.T) {
	db := dbtest.New(t)
	svc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, time.Minute), time.Hour)
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Version: "test", Settings: settings.New(db), StagingRetentionDefault: 7}))
	t.Cleanup(srv.Close)
	e := &testEnv{srv: srv}

	if r := e.do(t, "GET", "/api/v1/settings", "", false); r.Code != 401 {
		t.Fatalf("unauthenticated: %d", r.Code)
	}
	c := sessionCookie(e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"password-dev-123"}`, true))
	// akun baru wajib ganti password dulu (default password); lewati dengan mengganti
	if r := e.do(t, "POST", "/api/v1/auth/change-password", `{"current_password":"password-dev-123","new_password":"brand-new-password"}`, true, c); r.Code != 200 {
		t.Fatalf("change password: %d %v", r.Code, r.Body)
	}

	r := e.do(t, "GET", "/api/v1/settings", "", false, c)
	d, _ := r.Body["data"].(map[string]any)
	if r.Code != 200 || d["staging_retention_days"] != float64(7) || d["staging_retention_days_default"] != float64(7) ||
		d["staging_retention_days_min"] != float64(1) || d["staging_retention_days_max"] != float64(36500) {
		t.Fatalf("get default: %d %v", r.Code, r.Body)
	}

	if r := e.do(t, "PUT", "/api/v1/settings", `{"staging_retention_days":30}`, false, c); r.Code != 403 {
		t.Fatalf("PUT without CSRF header: %d, want 403", r.Code)
	}
	r = e.do(t, "PUT", "/api/v1/settings", `{"staging_retention_days":30}`, true, c)
	if d, _ := r.Body["data"].(map[string]any); r.Code != 200 || d["staging_retention_days"] != float64(30) {
		t.Fatalf("put: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/settings", "", false, c); r.Body["data"].(map[string]any)["staging_retention_days"] != float64(30) {
		t.Fatalf("not persisted: %v", r.Body)
	}

	for _, body := range []string{`{"staging_retention_days":0}`, `{"staging_retention_days":-3}`, `{"staging_retention_days":36501}`, `{}`} {
		if r := e.do(t, "PUT", "/api/v1/settings", body, true, c); r.Code != 422 {
			t.Errorf("PUT %s: %d, want 422", body, r.Code)
		}
	}
	if r := e.do(t, "PUT", "/api/v1/settings", `{"staging_retention_days":"x"}`, true, c); r.Code != 400 {
		t.Errorf("non-number: %d, want 400", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/settings", "", false, c); r.Body["data"].(map[string]any)["staging_retention_days"] != float64(30) {
		t.Fatalf("invalid PUT changed value: %v", r.Body)
	}
}
