package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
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
	if n := e.jobChanges.Load(); n != 1 {
		t.Fatalf("create must fire OnChange once, got %d", n)
	}
	if r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c); r.Code != 409 {
		t.Fatalf("duplicate name: %d", r.Code)
	}
	if n := e.jobChanges.Load(); n != 1 {
		t.Fatalf("failed create must not fire OnChange, got %d", n)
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
	if n := e.jobChanges.Load(); n != 2 {
		t.Fatalf("update must fire OnChange, got %d", n)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+created.Data.ID, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+created.Data.ID, "", true, c); r.Code != 404 {
		t.Fatalf("delete again: %d", r.Code)
	}
	if n := e.jobChanges.Load(); n != 3 {
		t.Fatalf("delete must fire OnChange, got %d", n)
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

// seedSucceededObject mencatat satu eksekusi sukses dengan satu objek di akun accID (queued_at = at).
func seedSucceededObject(t *testing.T, e *testEnv, jobID, accID, key string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	st := executions.NewStore(e.db)
	st.SetClock(func() time.Time { return at })
	ex, err := st.Enqueue(ctx, jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := st.Claim(ctx); err != nil || claimed == nil || claimed.ID != ex.ID {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := st.CreateDestinations(ctx, ex.ID, []executions.DestSpec{{AccountID: accID, ObjectKey: key}}); err != nil {
		t.Fatal(err)
	}
	ds, err := st.Destinations(ctx, ex.ID)
	if err != nil || len(ds) != 1 {
		t.Fatalf("destinations: %v %v", ds, err)
	}
	if err := st.MarkDestUploading(ctx, ds[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkDestSucceeded(ctx, ds[0].ID, 4); err != nil {
		t.Fatal(err)
	}
	if err := st.Finish(ctx, ex.ID, domain.StatusSucceeded, "", 1, 4); err != nil {
		t.Fatal(err)
	}
}

func deletedCount(t *testing.T, e *testEnv) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM execution_destinations WHERE deleted_at IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRetentionPreviewIsReadOnly(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	_, _, conn := seedAccountsAndConn(t, e, c)
	base := t.TempDir()
	r := e.do(t, "POST", "/api/v1/storage-accounts",
		fmt.Sprintf(`{"name":"ret","provider":"local","config":{"base_path":%q},"secrets":{}}`, filepath.ToSlash(base)), true, c)
	if r.Code != 200 && r.Code != 201 {
		t.Fatalf("account: %d %s", r.Code, r.Raw)
	}
	acc := decodeID(t, r)

	// tanpa kebijakan retensi: preview kosong, apply tidak menghapus apa pun
	plain := createJob(t, e, c, strings.Replace(jobBody(conn, acc), "Nightly PG", "No Policy", 1))
	if r := e.do(t, "GET", "/api/v1/jobs/"+plain+"/retention-preview", "", false, c); r.Code != 200 || !strings.Contains(r.Raw, `"data":[]`) {
		t.Fatalf("preview without policy: %d %s", r.Code, r.Raw)
	}

	body := strings.Replace(jobBody(conn, acc), `"destinations"`, `"retention_keep_last":1,"destinations"`, 1)
	id := createJob(t, e, c, body)
	now := time.Now()
	keys := []string{"pg/old.zip", "pg/mid.zip", "pg/new.zip"}
	for i, k := range keys {
		full := filepath.Join(base, filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		seedSucceededObject(t, e, id, acc, k, now.Add(time.Duration(i-3)*time.Hour))
	}

	r = e.do(t, "GET", "/api/v1/jobs/"+id+"/retention-preview", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Raw, "pg/old.zip") || !strings.Contains(r.Raw, "pg/mid.zip") || strings.Contains(r.Raw, "pg/new.zip") {
		t.Fatalf("preview: %d %s", r.Code, r.Raw)
	}
	if n := deletedCount(t, e); n != 0 {
		t.Fatalf("preview must not mark anything deleted, got %d", n)
	}
	for _, k := range keys {
		if _, err := os.Stat(filepath.Join(base, filepath.FromSlash(k))); err != nil {
			t.Fatalf("preview must not delete %s: %v", k, err)
		}
	}

	r = e.do(t, "POST", "/api/v1/jobs/"+id+"/retention-apply", "", true, c)
	if r.Code != 200 || !strings.Contains(r.Raw, `"deleted":2`) || !strings.Contains(r.Raw, `"errors":[]`) {
		t.Fatalf("apply: %d %s", r.Code, r.Raw)
	}
	if n := deletedCount(t, e); n != 2 {
		t.Fatalf("apply must mark 2 deleted, got %d", n)
	}
	for i, k := range keys {
		_, err := os.Stat(filepath.Join(base, filepath.FromSlash(k)))
		if gone := os.IsNotExist(err); gone != (i < 2) {
			t.Fatalf("%s: gone=%v err=%v", k, gone, err)
		}
	}
	if r := e.do(t, "GET", "/api/v1/jobs/"+id+"/retention-preview", "", false, c); r.Code != 200 || !strings.Contains(r.Raw, `"data":[]`) {
		t.Fatalf("preview after apply: %d %s", r.Code, r.Raw)
	}

	if r := e.do(t, "GET", "/api/v1/jobs/missing/retention-preview", "", false, c); r.Code != 404 {
		t.Fatalf("preview missing: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/missing/retention-apply", "", true, c); r.Code != 404 {
		t.Fatalf("apply missing: %d", r.Code)
	}
}

func TestJobRoutesRequireAllDeps(t *testing.T) {
	db := dbtest.New(t)
	svc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, time.Minute), time.Hour)
	// Pool/Execs/Retention tidak ada: rute job tidak boleh didaftarkan (tak ada panic setelah Enqueue).
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Jobs: jobs.NewStore(db), Version: "test"}))
	t.Cleanup(srv.Close)
	e := &testEnv{srv: srv, db: db}
	c := e.login(t)
	if r := e.do(t, "GET", "/api/v1/jobs", "", false, c); r.Code != 404 {
		t.Fatalf("want 404 when deps missing, got %d %s", r.Code, r.Raw)
	}
}
