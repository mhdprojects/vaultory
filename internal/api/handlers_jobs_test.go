package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// decodeID mengambil data.id dari respons; gagal bila body tidak valid.
func decodeID(t *testing.T, r resp) string {
	t.Helper()
	var v struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Raw), &v); err != nil || v.Data.ID == "" {
		t.Fatalf("no id in response (%v): %d %s", err, r.Code, r.Raw)
	}
	return v.Data.ID
}

// seedAccountsAndConn membuat 2 akun lokal dan 1 koneksi; mengembalikan id-nya.
func seedAccountsAndConn(t *testing.T, e *testEnv, c *http.Cookie) (a1, a2, conn string) {
	t.Helper()
	id := func(body string, path string) string {
		r := e.do(t, "POST", path, body, true, c)
		if r.Code != 200 && r.Code != 201 {
			t.Fatalf("seed %s: %d %s", path, r.Code, r.Raw)
		}
		return decodeID(t, r)
	}
	a1 = id(localBody(t, "local-1"), "/api/v1/storage-accounts")
	a2 = id(localBody(t, "local-2"), "/api/v1/storage-accounts")
	conn = id(pgBody, "/api/v1/connections")
	return
}

func jobBody(conn string, dests ...string) string {
	var ds []string
	for _, d := range dests {
		ds = append(ds, fmt.Sprintf(`{"account_id":%q,"remote_dir":"pg"}`, d))
	}
	return fmt.Sprintf(`{"name":"Nightly PG","job_type":"database","connection_id":%q,"schedule_cron":"0 23 * * *","timezone":"Asia/Jakarta","destinations":[%s]}`,
		conn, strings.Join(ds, ","))
}

func createJob(t *testing.T, e *testEnv, c *http.Cookie, body string) string {
	t.Helper()
	r := e.do(t, "POST", "/api/v1/jobs", body, true, c)
	if r.Code != 201 {
		t.Fatalf("create job: %d %s", r.Code, r.Raw)
	}
	return decodeID(t, r)
}

func TestJobsRequireAuthAndCSRF(t *testing.T) {
	e := newFullEnv(t)
	if r := e.do(t, "GET", "/api/v1/jobs", "", false); r.Code != 401 {
		t.Fatalf("want 401, got %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/x/retention-apply", "", true); r.Code != 401 {
		t.Fatalf("apply unauthenticated: want 401, got %d", r.Code)
	}
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	if r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), false, c); r.Code != 403 || errCode(r) != "csrf" {
		t.Fatalf("create without csrf: %d %s", r.Code, r.Raw)
	}
	id := createJob(t, e, c, jobBody(conn, a1))
	for _, p := range []string{"/run", "/retention-apply"} {
		if r := e.do(t, "POST", "/api/v1/jobs/"+id+p, "", false, c); r.Code != 403 || errCode(r) != "csrf" {
			t.Fatalf("%s without csrf: %d %s", p, r.Code, r.Raw)
		}
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+id, "", false, c); r.Code != 403 {
		t.Fatalf("delete without csrf: %d", r.Code)
	}
	if e.pool.wakes.Load() != 0 {
		t.Fatal("rejected run must not wake the pool")
	}
}

func TestJobCRUDAndSchedulerSyncCallback(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, a2, conn := seedAccountsAndConn(t, e, c)

	r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1, a2), true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Raw)
	}
	var created struct {
		Data struct {
			ID           string `json:"id"`
			Destinations []any  `json:"destinations"`
			ZipLevel     int    `json:"zip_level"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Raw), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.Data.Destinations) != 2 || created.Data.ZipLevel != 6 {
		t.Fatalf("%+v", created.Data)
	}
	if strings.Contains(r.Raw, "s3cret") {
		t.Fatalf("connection password leaked: %s", r.Raw)
	}
	if r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c); r.Code != 409 {
		t.Fatalf("duplicate name: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/jobs", "", false, c); r.Code != 200 || !strings.Contains(r.Raw, "Nightly PG") {
		t.Fatalf("list: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "GET", "/api/v1/jobs/"+created.Data.ID, "", false, c); r.Code != 200 || !strings.Contains(r.Raw, "Nightly PG") {
		t.Fatalf("get: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "GET", "/api/v1/jobs/missing", "", false, c); r.Code != 404 {
		t.Fatalf("get missing: %d", r.Code)
	}
	upd := strings.Replace(jobBody(conn, a2), "Nightly PG", "Renamed", 1)
	if r := e.do(t, "PUT", "/api/v1/jobs/"+created.Data.ID, upd, true, c); r.Code != 200 || !strings.Contains(r.Raw, "Renamed") {
		t.Fatalf("update: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "PUT", "/api/v1/jobs/missing", upd, true, c); r.Code != 404 {
		t.Fatalf("update missing: %d", r.Code)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+created.Data.ID, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+created.Data.ID, "", true, c); r.Code != 404 {
		t.Fatalf("delete again: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/jobs", "", false, c); r.Code != 200 || !strings.Contains(r.Raw, `"data":[]`) {
		t.Fatalf("empty list must be []: %d %s", r.Code, r.Raw)
	}
}

func TestJobValidationErrors(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	bad := strings.Replace(jobBody(conn, a1), "0 23 * * *", "nonsense", 1)
	// 422 konsisten dengan mapStoreError (validasi koneksi/akun).
	if r := e.do(t, "POST", "/api/v1/jobs", bad, true, c); r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("bad cron: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", "/api/v1/jobs", `{"name":`, true, c); r.Code != 400 {
		t.Fatalf("malformed json: %d %s", r.Code, r.Raw)
	}
}

func TestJobDeleteBusyIsConflict(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	id := createJob(t, e, c, jobBody(conn, a1))
	if r := e.do(t, "POST", "/api/v1/jobs/"+id+"/run", "", true, c); r.Code != 202 {
		t.Fatalf("run: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+id, "", true, c); r.Code != 409 || errCode(r) != "busy" {
		t.Fatalf("delete busy: %d %s", r.Code, r.Raw)
	}
}

func TestRunNowEnqueuesWakesAndRejectsOverlap(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	id := createJob(t, e, c, jobBody(conn, a1))

	r := e.do(t, "POST", "/api/v1/jobs/"+id+"/run", "", true, c)
	if r.Code != 202 || !strings.Contains(r.Raw, `"queued"`) {
		t.Fatalf("run: %d %s", r.Code, r.Raw)
	}
	if n := e.pool.wakes.Load(); n != 1 {
		t.Fatalf("pool must be woken, wakes=%d", n)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/"+id+"/run", "", true, c); r.Code != 409 {
		t.Fatalf("overlap must be 409, got %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/missing/run", "", true, c); r.Code != 404 {
		t.Fatalf("missing job: %d", r.Code)
	}
	if n := e.pool.wakes.Load(); n != 1 {
		t.Fatalf("failed runs must not wake the pool, wakes=%d", n)
	}
}

func TestRetentionPreviewIsReadOnly(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	id := createJob(t, e, c, jobBody(conn, a1))
	r := e.do(t, "GET", "/api/v1/jobs/"+id+"/retention-preview", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"data":[]`) {
		t.Fatalf("preview: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/"+id+"/retention-apply", "", true, c); r.Code != 200 || !strings.Contains(r.Raw, `"deleted":0`) {
		t.Fatalf("apply: %d %s", r.Code, r.Raw)
	}
	if r := e.do(t, "GET", "/api/v1/jobs/missing/retention-preview", "", false, c); r.Code != 404 {
		t.Fatalf("preview missing: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/missing/retention-apply", "", true, c); r.Code != 404 {
		t.Fatalf("apply missing: %d", r.Code)
	}
}
