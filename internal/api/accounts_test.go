package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/secret"
)

const testRedirect = "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback"

func accountsEnvDB(t *testing.T) (*testEnv, *http.Cookie, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{2}, 32))
	svc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, time.Minute), time.Hour)
	acc := accounts.NewService(accounts.NewStore(db, box), accounts.NewFactory(), testRedirect)
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Accounts: acc, Version: "test"}))
	t.Cleanup(srv.Close)
	e := &testEnv{srv: srv}
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)
	return e, sessionCookie(r), db
}

func accountsEnv(t *testing.T) (*testEnv, *http.Cookie) {
	e, c, _ := accountsEnvDB(t)
	return e, c
}

func localBody(t *testing.T, name string) string {
	base := strings.ReplaceAll(t.TempDir(), `\`, `/`)
	return fmt.Sprintf(`{"name":%q,"provider":"local","config":{"base_path":%q},"secrets":{}}`, name, base)
}

func TestAccountsRequireAuth(t *testing.T) {
	e, _ := accountsEnv(t)
	if r := e.do(t, "GET", "/api/v1/storage-accounts", "", false); r.Code != 401 {
		t.Fatalf("code %d", r.Code)
	}
}

func TestAccountsCRUDAndTest(t *testing.T) {
	e, c := accountsEnv(t)

	r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-1"), true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %v", r.Code, r.Body)
	}
	id := r.Body["data"].(map[string]any)["id"].(string)

	if r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-1"), true, c); r.Code != 409 || errCode(r) != "name_taken" {
		t.Fatalf("duplicate name: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "local-2"), true, c); r.Code != 201 {
		t.Fatalf("second account: %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c)
	if list := r.Body["data"].([]any); len(list) != 2 {
		t.Fatalf("list = %d", len(list))
	}

	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c)
	if r.Body["data"].(map[string]any)["last_test_ok"] != true {
		t.Fatalf("last_test_ok not recorded: %v", r.Body)
	}

	upd := localBody(t, "renamed")
	if r := e.do(t, "PUT", "/api/v1/storage-accounts/"+id, upd, true, c); r.Code != 200 {
		t.Fatalf("update: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "DELETE", "/api/v1/storage-accounts/"+id, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c); r.Code != 404 {
		t.Fatalf("get deleted: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c); r.Code != 404 {
		t.Fatalf("test deleted: %d", r.Code)
	}
}

func TestAccountsValidationReturns422WithCleanMessage(t *testing.T) {
	e, c := accountsEnv(t)
	r := e.do(t, "POST", "/api/v1/storage-accounts", `{"name":"x","provider":"local","config":{"base_path":"relative"},"secrets":{}}`, true, c)
	if r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("code %d %v", r.Code, r.Body)
	}
	msg := r.Body["error"].(map[string]any)["message"].(string)
	if strings.Contains(msg, "accounts:") {
		t.Fatalf("internal prefix leaked: %q", msg)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts", `{"name":"  ","provider":"local","config":{},"secrets":{}}`, true, c)
	if r.Code != 422 {
		t.Fatalf("blank name: %d", r.Code)
	}
}

func TestSecretsNeverReturned(t *testing.T) {
	e, c := accountsEnv(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"TOP-SECRET-VALUE"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %v", r.Code, r.Body)
	}
	raw, _ := json.Marshal(r.Body)
	if strings.Contains(string(raw), "TOP-SECRET-VALUE") {
		t.Fatalf("secret leaked in create response: %s", raw)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c)
	raw, _ = json.Marshal(r.Body)
	if strings.Contains(string(raw), "TOP-SECRET-VALUE") || !strings.Contains(string(raw), `"client_secret":true`) {
		t.Fatalf("list response wrong: %s", raw)
	}
}

func TestAccountsTestInputOptionalAccountID(t *testing.T) {
	e, c := accountsEnv(t)
	// tanpa account_id: uji konfigurasi mentah (tidak disimpan)
	r := e.do(t, "POST", "/api/v1/storage-accounts/test", localBody(t, "unsaved"), true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test-input: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts", "", false, c); len(r.Body["data"].([]any)) != 0 {
		t.Fatal("test-input must not persist")
	}
	// account_id tak dikenal: hasil OK=false (bukan error HTTP)
	body := strings.Replace(localBody(t, "x"), "{", `{"account_id":"nope",`, 1)
	r = e.do(t, "POST", "/api/v1/storage-accounts/test", body, true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != false {
		t.Fatalf("unknown account_id: %d %v", r.Code, r.Body)
	}
}

func TestSecretsUnreadableMapsTo409AndIsRepairable(t *testing.T) {
	e, c, db := accountsEnvDB(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"OLD-SECRET"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	id := r.Body["data"].(map[string]any)["id"].(string)
	if _, err := db.Exec(`UPDATE storage_accounts SET secrets_enc='garbage' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}

	r = e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c)
	if r.Code != 409 || errCode(r) != "secrets_unreadable" {
		t.Fatalf("get: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/storage-accounts", "", false, c) // daftar tetap tampil dengan flag
	if list := r.Body["data"].([]any); len(list) != 1 || list[0].(map[string]any)["secrets_unreadable"] != true {
		t.Fatalf("list: %v", r.Body)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/gdrive/authorize", "", true, c)
	if r.Code != 409 || errCode(r) != "secrets_unreadable" {
		t.Fatalf("authorize: %d %v", r.Code, r.Body)
	}
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/test", "", true, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["ok"] != false {
		t.Fatalf("test: %d %v", r.Code, r.Body)
	}
	fix := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"NEW-SECRET"}}`
	if r := e.do(t, "PUT", "/api/v1/storage-accounts/"+id, fix, true, c); r.Code != 200 {
		t.Fatalf("repair: %d %v", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c); r.Code != 200 {
		t.Fatalf("get after repair: %d %v", r.Code, r.Body)
	}
}

func TestSFTPHostKeyErrorMapping(t *testing.T) {
	e, c := accountsEnv(t)
	r := e.do(t, "POST", "/api/v1/storage-accounts/sftp-hostkey", `{"host":"","port":22}`, true, c)
	if r.Code != 422 || errCode(r) != "validation" {
		t.Fatalf("invalid: %d %v", r.Code, r.Body)
	}
	// 127.0.0.1 diblokir SafeDialer -> kegagalan scan, bukan validasi
	r = e.do(t, "POST", "/api/v1/storage-accounts/sftp-hostkey", `{"host":"127.0.0.1","port":22}`, true, c)
	if r.Code != 502 || errCode(r) != "scan_failed" {
		t.Fatalf("blocked: %d %v", r.Code, r.Body)
	}
}

func TestGDriveAuthorizeUsesConfiguredRedirect(t *testing.T) {
	e, c := accountsEnv(t)
	body := `{"name":"g1","provider":"gdrive","config":{"client_id":"cid"},"secrets":{"client_secret":"cs-value"}}`
	r := e.do(t, "POST", "/api/v1/storage-accounts", body, true, c)
	id := r.Body["data"].(map[string]any)["id"].(string)
	r = e.do(t, "POST", "/api/v1/storage-accounts/"+id+"/gdrive/authorize", "", true, c)
	if r.Code != 200 {
		t.Fatalf("authorize: %d %v", r.Code, r.Body)
	}
	u := r.Body["data"].(map[string]any)["url"].(string)
	if !strings.Contains(u, url.QueryEscape(testRedirect)) || !strings.Contains(u, "code_challenge_method=S256") {
		t.Fatalf("url = %q", u)
	}
}

func callbackLocation(t *testing.T, e *testEnv, query string) *url.URL {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(e.srv.URL + "/api/v1/oauth/gdrive/callback?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("status %d", res.StatusCode)
	}
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestGDriveCallbackBadStateRedirectsWithFixedMessage(t *testing.T) {
	e, _ := accountsEnv(t)
	loc := callbackLocation(t, e, "state=bogus&code=x")
	q := loc.Query()
	if q.Get("gdrive") != "error" || q.Get("message") != "invalid or expired authorization state" {
		t.Fatalf("location %q", loc)
	}
}

func TestGDriveCallbackNeverReflectsProviderError(t *testing.T) {
	e, _ := accountsEnv(t)
	loc := callbackLocation(t, e, "error="+url.QueryEscape("<script>alert(1)</script>"))
	q := loc.Query()
	if q.Get("gdrive") != "error" || strings.Contains(q.Get("message"), "script") || q.Get("message") == "" {
		t.Fatalf("location %q", loc)
	}
}

func TestAccountRetentionDaysAPI(t *testing.T) {
	e, c := accountsEnv(t)
	withDays := func(t *testing.T, name string, days string) string {
		return strings.Replace(localBody(t, name), `"secrets":{}`, `"secrets":{},"retention_days":`+days, 1)
	}
	data := func(r resp) map[string]any { d, _ := r.Body["data"].(map[string]any); return d }

	// tanpa field → default 7
	r := e.do(t, "POST", "/api/v1/storage-accounts", localBody(t, "a"), true, c)
	if r.Code != 201 || data(r)["retention_days"] != float64(7) {
		t.Fatalf("default: %d %v", r.Code, r.Body)
	}
	id := data(r)["id"].(string)

	// ubah per akun
	r = e.do(t, "PUT", "/api/v1/storage-accounts/"+id, withDays(t, "a", "30"), true, c)
	if r.Code != 200 || data(r)["retention_days"] != float64(30) {
		t.Fatalf("update to 30: %d %v", r.Code, r.Body)
	}
	// klien yang tidak mengirim field: tidak berubah
	if r = e.do(t, "PUT", "/api/v1/storage-accounts/"+id, localBody(t, "a"), true, c); data(r)["retention_days"] != float64(30) {
		t.Fatalf("omitted must keep 30: %d %v", r.Code, r.Body)
	}
	// 0 = nonaktif
	if r = e.do(t, "PUT", "/api/v1/storage-accounts/"+id, withDays(t, "a", "0"), true, c); r.Code != 200 || data(r)["retention_days"] != float64(0) {
		t.Fatalf("0: %d %v", r.Code, r.Body)
	}
	// invalid → 422, nilai tidak berubah
	for _, bad := range []string{"-1", "36501"} {
		if r = e.do(t, "PUT", "/api/v1/storage-accounts/"+id, withDays(t, "a", bad), true, c); r.Code != 422 {
			t.Errorf("retention_days=%s: %d, want 422", bad, r.Code)
		}
	}
	if r = e.do(t, "POST", "/api/v1/storage-accounts", withDays(t, "b", "-5"), true, c); r.Code != 422 {
		t.Errorf("create with -5: %d, want 422", r.Code)
	}
	if r = e.do(t, "GET", "/api/v1/storage-accounts/"+id, "", false, c); data(r)["retention_days"] != float64(0) {
		t.Fatalf("get: %v", r.Body)
	}
}
