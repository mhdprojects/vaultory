package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, err := secret.NewBox(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db, box), db
}

func gdriveInput(name, token string) Input {
	return Input{Name: name, Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`),
		Secrets: storage.Secrets{ClientSecret: "cs-" + name, RefreshToken: token}}
}

func TestMultipleAccountsSameProvider(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a1, err := s.Create(ctx, gdriveInput("gdrive-1", "tok1"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.Create(ctx, gdriveInput("gdrive-2", "tok2"))
	if err != nil {
		t.Fatal(err)
	}
	if a1.ID == a2.ID {
		t.Fatal("ids must differ")
	}
	got1, _ := s.Get(ctx, a1.ID)
	got2, _ := s.Get(ctx, a2.ID)
	if got1.Secrets.RefreshToken != "tok1" || got2.Secrets.RefreshToken != "tok2" {
		t.Fatalf("tokens crossed: %q %q", got1.Secrets.RefreshToken, got2.Secrets.RefreshToken)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d err=%v", len(list), err)
	}
}

func TestSecretsAreEncryptedAtRest(t *testing.T) {
	s, db := newStore(t)
	if _, err := s.Create(context.Background(), gdriveInput("g", "super-refresh-token")); err != nil {
		t.Fatal(err)
	}
	var enc, cfg string
	db.QueryRow(`SELECT secrets_enc, config_json FROM storage_accounts`).Scan(&enc, &cfg)
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "super-refresh-token") || strings.Contains(cfg, "super-refresh-token") {
		t.Fatalf("secrets not encrypted: %q / %q", enc, cfg)
	}
}

func TestEmptySecretsStoredEmpty(t *testing.T) {
	s, db := newStore(t)
	s.Create(context.Background(), Input{Name: "loc", Provider: ProviderLocal, Config: raw(`{"base_path":"/x"}`)})
	var enc string
	db.QueryRow(`SELECT secrets_enc FROM storage_accounts`).Scan(&enc)
	if enc != "" {
		t.Fatalf("expected empty secrets_enc, got %q", enc)
	}
}

func TestDuplicateNameRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Create(ctx, gdriveInput("same", "a"))
	if _, err := s.Create(ctx, gdriveInput("same", "b")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestUpdateKeepsBlankSecretsAndRenames(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "keep-me"))

	in := Input{Name: "g-renamed", Provider: ProviderGDrive, Config: raw(`{"client_id":"new-cid"}`),
		Secrets: storage.Secrets{ClientSecret: "new-cs"}}
	upd, err := s.Update(ctx, a.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != "g-renamed" || string(upd.Config) != `{"client_id":"new-cid"}` {
		t.Fatalf("update not applied: %+v", upd)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.Secrets.RefreshToken != "keep-me" || got.Secrets.ClientSecret != "new-cs" {
		t.Fatalf("secret merge wrong: %+v", got.Secrets)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestUpdateCannotChangeProvider(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	_, err := s.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderS3, Config: raw(`{}`)})
	if err == nil {
		t.Fatal("changing provider must fail")
	}
}

func TestDeleteBlockedWhenUsedByJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at) VALUES('j1','Nightly','files','{"paths":["/x"]}','x','x')`)
	db.Exec(`INSERT INTO backup_job_destinations(job_id,account_id) VALUES('j1',?)`, a.ID)

	err := s.Delete(ctx, a.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) || len(inUse.Jobs) != 1 || inUse.Jobs[0] != "Nightly" {
		t.Fatalf("want InUseError listing Nightly, got %v", err)
	}
	db.Exec(`DELETE FROM backup_job_destinations`)
	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound after delete, got %v", err)
	}
}

func TestRecordTest(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	if err := s.RecordTest(ctx, a.ID, false, "auth failed"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestMessage != "auth failed" || got.LastTestAt == nil {
		t.Fatalf("test result not recorded: %+v", got)
	}
}

func TestNoPlaintextSecretsInDBOrJSON(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	in := Input{Name: "all", Provider: ProviderS3, Config: raw(`{}`), Secrets: storage.Secrets{
		Password: "pw-PLAIN", PrivateKey: "pk-PLAIN", Passphrase: "pp-PLAIN", ClientSecret: "cs-PLAIN",
		RefreshToken: "rt-PLAIN", AccessKey: "ak-PLAIN", SecretKey: "sk-PLAIN"}}
	a, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, a.ID, Input{Name: "all", Provider: ProviderS3, Config: raw(`{}`), Secrets: storage.Secrets{Password: "pw2-PLAIN"}}); err != nil {
		t.Fatal(err)
	}
	var dump string
	rows, err := db.Query(`SELECT id||name||provider||config_json||secrets_enc||created_at||updated_at||last_test_message FROM storage_accounts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var r string
		rows.Scan(&r)
		dump += r
	}
	rows.Close()
	if strings.Contains(dump, "PLAIN") {
		t.Fatalf("plaintext secret in database: %q", dump)
	}
	got, _ := s.Get(ctx, a.ID)
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "PLAIN") {
		t.Fatalf("Account JSON leaked secrets: %s", b)
	}
	if got.Secrets.Password != "pw2-PLAIN" || got.Secrets.SecretKey != "sk-PLAIN" {
		t.Fatalf("round trip wrong: %+v", got.Secrets)
	}
}

func TestDeleteBlockedByExecutionHistory(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	mustExec(t, db, `INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at) VALUES('j1','Nightly','files','{"paths":["/x"]}','x','x')`)
	mustExec(t, db, `INSERT INTO backup_executions(id,job_id,trigger_type,status,queued_at) VALUES('e1','j1','manual','succeeded','x')`)
	mustExec(t, db, `INSERT INTO execution_destinations(id,execution_id,account_id,object_key,status) VALUES('d1','e1',?, 'k','succeeded')`, a.ID)
	err := s.Delete(ctx, a.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("want InUseError, got %v", err)
	}
	if strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("raw FK error leaked: %v", err)
	}
	if _, err := s.Get(ctx, a.ID); err != nil {
		t.Fatalf("account must survive: %v", err)
	}
}

func TestDeleteUnknownID(t *testing.T) {
	s, _ := newStore(t)
	if err := s.Delete(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestValidation(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	good, err := s.Create(ctx, gdriveInput("ok", "t"))
	if err != nil {
		t.Fatal(err)
	}
	bad := map[string]Input{
		"empty name":    {Name: "   ", Provider: ProviderLocal, Config: raw(`{"a":1}`)},
		"control char":  {Name: "a\x00b", Provider: ProviderLocal, Config: raw(`{"a":1}`)},
		"newline":       {Name: "a\nb", Provider: ProviderLocal, Config: raw(`{"a":1}`)},
		"bad provider":  {Name: "x", Provider: "nope", Config: raw(`{"a":1}`)},
		"invalid json":  {Name: "x", Provider: ProviderLocal, Config: raw(`{bad`)},
		"not an object": {Name: "x", Provider: ProviderLocal, Config: raw(`[1]`)},
		"null config":   {Name: "x", Provider: ProviderLocal, Config: raw(`null`)},
		"string config": {Name: "x", Provider: ProviderLocal, Config: raw(`"s"`)},
	}
	for name, in := range bad {
		if _, err := s.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("create %s: want ErrInvalid, got %v", name, err)
		}
		up := in
		up.Provider = ProviderGDrive
		if name == "bad provider" {
			up.Provider = "nope"
		}
		if _, err := s.Update(ctx, good.ID, up); !errors.Is(err, ErrInvalid) {
			t.Errorf("update %s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestUpdateProviderChangeSentinel(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	_, err := s.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderS3, Config: raw(`{"a":1}`)})
	if !errors.Is(err, ErrProviderChange) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrProviderChange wrapping ErrInvalid, got %v", err)
	}
}

func TestUpdateDuplicateName(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Create(ctx, gdriveInput("one", "t"))
	b, _ := s.Create(ctx, gdriveInput("two", "t"))
	if _, err := s.Update(ctx, b.ID, gdriveInput("one", "")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestListToleratesCorruptSecrets(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	s.Create(ctx, gdriveInput("a-good", "t"))
	bad, _ := s.Create(ctx, gdriveInput("b-bad", "t"))
	mustExec(t, db, `UPDATE storage_accounts SET secrets_enc='v1:corrupt!!' WHERE id=?`, bad.ID)
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d err=%v", len(list), err)
	}
	var good, broken Account
	for _, a := range list {
		if a.ID == bad.ID {
			broken = a
		} else {
			good = a
		}
	}
	if !broken.SecretsUnreadable || len(broken.Public().SecretsSet) != 0 || !broken.Public().SecretsUnreadable {
		t.Fatalf("broken account not flagged: %+v", broken)
	}
	if good.SecretsUnreadable || good.Secrets.RefreshToken != "t" {
		t.Fatalf("good account wrong: %+v", good)
	}
	b, _ := json.Marshal(broken.Public())
	if !strings.Contains(string(b), `"secrets_unreadable":true`) {
		t.Fatalf("json missing flag: %s", b)
	}
	if _, err := s.Get(ctx, bad.ID); err == nil {
		t.Fatal("Get should still return decrypt error")
	}
}

func TestRecordTestUnknownID(t *testing.T) {
	s, _ := newStore(t)
	if err := s.RecordTest(context.Background(), "nope", true, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestConcurrentUpdatesKeepAllSecrets(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, err := s.Create(ctx, Input{Name: "c", Provider: ProviderS3, Config: raw(`{"a":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	fields := []func(*storage.Secrets, string){
		func(s *storage.Secrets, v string) { s.Password = v },
		func(s *storage.Secrets, v string) { s.PrivateKey = v },
		func(s *storage.Secrets, v string) { s.Passphrase = v },
		func(s *storage.Secrets, v string) { s.ClientSecret = v },
		func(s *storage.Secrets, v string) { s.RefreshToken = v },
		func(s *storage.Secrets, v string) { s.AccessKey = v },
		func(s *storage.Secrets, v string) { s.SecretKey = v },
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i, set := range fields {
		wg.Add(2)
		go func() {
			defer wg.Done()
			in := Input{Name: "c", Provider: ProviderS3, Config: raw(`{"a":1}`)}
			set(&in.Secrets, fmt.Sprintf("v%d", i))
			if _, err := s.Update(ctx, a.ID, in); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := s.RecordTest(ctx, a.ID, true, "ok"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	sec := got.Secrets
	if sec.Password == "" || sec.PrivateKey == "" || sec.Passphrase == "" || sec.ClientSecret == "" ||
		sec.RefreshToken == "" || sec.AccessKey == "" || sec.SecretKey == "" {
		t.Fatalf("lost secret update: %+v", map[string]bool(sec.Set()))
	}
	if got.LastTestOK == nil || !*got.LastTestOK {
		t.Fatal("RecordTest lost")
	}
}

func TestRetentionDaysDefaultAndUpdate(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, err := s.Create(ctx, gdriveInput("g", "t"))
	if err != nil {
		t.Fatal(err)
	}
	if a.RetentionDays != DefaultRetentionDays || DefaultRetentionDays != 7 {
		t.Fatalf("default retention = %d, want 7", a.RetentionDays)
	}
	if a.Public().RetentionDays != 7 {
		t.Fatal("public view must expose retention_days")
	}

	in := gdriveInput("g", "")
	thirty := 30
	in.RetentionDays = &thirty
	if a, err = s.Update(ctx, a.ID, in); err != nil || a.RetentionDays != 30 {
		t.Fatalf("update to 30: %d %v", a.RetentionDays, err)
	}
	// nil pada update = tidak diubah (klien lama yang tidak mengirim field ini)
	in.RetentionDays = nil
	if a, err = s.Update(ctx, a.ID, in); err != nil || a.RetentionDays != 30 {
		t.Fatalf("nil must keep 30: %d %v", a.RetentionDays, err)
	}
	// 0 = nonaktif (tidak pernah dihapus)
	zero := 0
	in.RetentionDays = &zero
	if a, err = s.Update(ctx, a.ID, in); err != nil || a.RetentionDays != 0 {
		t.Fatalf("0 disables: %d %v", a.RetentionDays, err)
	}
	if d, err := s.RetentionDays(ctx, a.ID); err != nil || d != 0 {
		t.Fatalf("RetentionDays = %d %v", d, err)
	}
}

func TestRetentionDaysValidation(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	for _, bad := range []int{-1, MaxRetentionDays + 1} {
		in := gdriveInput("bad", "t")
		in.RetentionDays = &bad
		if _, err := s.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("create with %d: err = %v, want ErrInvalid", bad, err)
		}
	}
	max := MaxRetentionDays
	in := gdriveInput("ok", "t")
	in.RetentionDays = &max
	if a, err := s.Create(ctx, in); err != nil || a.RetentionDays != MaxRetentionDays {
		t.Fatalf("max accepted: %v %v", a.RetentionDays, err)
	}
}

func TestRetentionDaysUnreadableSecretsStillReadable(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdriveInput("g", "t"))
	if _, err := db.Exec(`UPDATE storage_accounts SET secrets_enc='garbage' WHERE id=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if d, err := s.RetentionDays(ctx, a.ID); err != nil || d != 7 {
		t.Fatalf("must not need secrets: %d %v", d, err)
	}
}
