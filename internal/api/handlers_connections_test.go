package api

import (
	"encoding/json"
	"strings"
	"testing"
)

const pgBody = `{"name":"prod-pg","db_type":"postgres","host":"db.local","username":"backup","password":"s3cret","database_name":"appdb"}`

func TestConnectionsRequireAuth(t *testing.T) {
	e := newFullEnv(t)
	if r := e.do(t, "GET", "/api/v1/connections", "", false); r.Code != 401 {
		t.Fatalf("want 401, got %d", r.Code)
	}
}

func TestConnectionsRequireCSRF(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	if r := e.do(t, "POST", "/api/v1/connections", pgBody, false, c); r.Code != 403 || errCode(r) != "csrf" {
		t.Fatalf("want 403 csrf, got %d %s", r.Code, r.Raw)
	}
}

func TestConnectionCRUDNeverLeaksPassword(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	if r.Code != 201 && r.Code != 200 {
		t.Fatalf("create: %d %s", r.Code, r.Raw)
	}
	if strings.Contains(r.Raw, "s3cret") {
		t.Fatalf("password leaked: %s", r.Raw)
	}
	var created struct {
		Data struct {
			ID          string `json:"id"`
			PasswordSet bool   `json:"password_set"`
			Port        int    `json:"port"`
		} `json:"data"`
	}
	json.Unmarshal([]byte(r.Raw), &created)
	if !created.Data.PasswordSet || created.Data.Port != 5432 {
		t.Fatalf("%+v", created.Data)
	}
	if r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c); r.Code != 409 {
		t.Fatalf("duplicate must be 409, got %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/connections", "", false, c)
	if strings.Contains(r.Raw, "s3cret") || !strings.Contains(r.Raw, "prod-pg") || !strings.Contains(r.Raw, `"health"`) {
		t.Fatalf("list: %s", r.Raw)
	}
	upd := `{"name":"prod-pg","db_type":"postgres","host":"other.local","username":"backup","database_name":"appdb"}`
	if r := e.do(t, "PUT", "/api/v1/connections/"+created.Data.ID, upd, true, c); r.Code != 200 || strings.Contains(r.Raw, "s3cret") {
		t.Fatalf("update w/o password: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "DELETE", "/api/v1/connections/"+created.Data.ID, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/connections/"+created.Data.ID, "", false, c); r.Code != 404 {
		t.Fatalf("get after delete: %d", r.Code)
	}
}

func TestConnectionValidationReturns422(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", `{"name":"x","db_type":"oracle","host":"h","username":"u","password":"p","database_name":"d"}`, true, c)
	if r.Code != 422 || !strings.Contains(r.Raw, "validation") || strings.Contains(r.Raw, "connections:") {
		t.Fatalf("%d %s", r.Code, r.Raw)
	}
	// test koneksi (belum disimpan) memakai validasi yang sama
	r = e.do(t, "POST", "/api/v1/connections/test", `{"name":"x","db_type":"postgres","host":"-x","username":"u","password":"p","database_name":"d"}`, true, c)
	if r.Code != 422 {
		t.Fatalf("test input validation: %d %s", r.Code, r.Raw)
	}
}

func TestConnectionUnreadablePasswordIsRepairable(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	var created struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Raw), &created)
	// simulasikan password_enc korup (mis. kunci enkripsi salah)
	if _, err := e.db.Exec(`UPDATE database_connections SET password_enc='v1:garbage'`); err != nil {
		t.Fatal(err)
	}
	// tampilan memakai GetTolerant: tetap bisa dilihat, dengan flag password_unreadable
	r = e.do(t, "GET", "/api/v1/connections/"+created.Data.ID, "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"password_unreadable":true`) {
		t.Fatalf("get: %d %s", r.Code, r.Raw)
	}
	// check-now butuh dekripsi -> 409 secrets_unreadable
	r = e.do(t, "POST", "/api/v1/connections/"+created.Data.ID+"/health-check", "", true, c)
	if r.Code != 409 || !strings.Contains(r.Raw, "secrets_unreadable") {
		t.Fatalf("check now: %d %s", r.Code, r.Raw)
	}
	// riwayat health tetap terbaca
	if r := e.do(t, "GET", "/api/v1/connections/"+created.Data.ID+"/health", "", false, c); r.Code != 200 {
		t.Fatalf("history: %d %s", r.Code, r.Raw)
	}
	// perbaikan: PUT dengan password baru
	fix := `{"name":"prod-pg","db_type":"postgres","host":"db.local","username":"backup","password":"n3w","database_name":"appdb"}`
	if r := e.do(t, "PUT", "/api/v1/connections/"+created.Data.ID, fix, true, c); r.Code != 200 || !strings.Contains(r.Raw, `"password_unreadable":false`) {
		t.Fatalf("repair: %d %s", r.Code, r.Raw)
	}
}

func TestHealthCheckEndpoints(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections/test", pgBody, true, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"healthy"`) {
		t.Fatalf("test unsaved: %d %s", r.Code, r.Raw)
	}
	r = e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	var created struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Raw), &created)
	r = e.do(t, "POST", "/api/v1/connections/"+created.Data.ID+"/health-check", "", true, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"healthy"`) {
		t.Fatalf("check now: %d %s", r.Code, r.Raw)
	}
	r = e.do(t, "GET", "/api/v1/connections/"+created.Data.ID+"/health?limit=5", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"healthy"`) {
		t.Fatalf("history: %d %s", r.Code, r.Raw)
	}
	// bentuk JSON snake_case sesuai kontrak frontend
	recs, _ := r.Body["data"].([]any)
	if len(recs) == 0 {
		t.Fatalf("history empty: %s", r.Raw)
	}
	rec := recs[0].(map[string]any)
	for _, k := range []string{"status", "latency_ms", "message", "checked_at"} {
		if _, ok := rec[k]; !ok {
			t.Fatalf("history record missing %q: %v", k, rec)
		}
	}
	if r := e.do(t, "POST", "/api/v1/connections/missing/health-check", "", true, c); r.Code != 404 {
		t.Fatalf("missing: %d", r.Code)
	}
}

func TestConnectionDuplicate(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	src := decodeID(t, e.do(t, "POST", "/api/v1/connections", pgBody, true, c))
	url := "/api/v1/connections/" + src + "/duplicate"
	r := e.do(t, "POST", url, `{"name":"prod-pg-copy","database_name":"otherdb"}`, true, c)
	if r.Code != 201 || strings.Contains(r.Raw, "s3cret") ||
		!strings.Contains(r.Raw, `"database_name":"otherdb"`) || !strings.Contains(r.Raw, `"password_set":true`) {
		t.Fatalf("duplicate: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", url, `{"name":"prod-pg-copy","database_name":"x"}`, true, c); r.Code != 409 {
		t.Fatalf("name taken: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", url, `{"name":"n2","database_name":""}`, true, c); r.Code != 422 {
		t.Fatalf("empty database: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", "/api/v1/connections/nope/duplicate", `{"name":"n3","database_name":"x"}`, true, c); r.Code != 404 {
		t.Fatalf("unknown source: %d", r.Code)
	}
	if r := e.do(t, "POST", url, `{"name":"n4","database_name":"x"}`, true); r.Code != 401 {
		t.Fatalf("no auth: %d", r.Code)
	}
}
