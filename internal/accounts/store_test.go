package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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

func gdrive(name, token string) Input {
	return Input{Name: name, Provider: ProviderGDrive, Config: raw(`{"client_id":"cid"}`),
		Secrets: storage.Secrets{ClientSecret: "cs-" + name, RefreshToken: token}}
}

func TestMultipleAccountsSameProvider(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a1, err := s.Create(ctx, gdrive("gdrive-1", "tok1"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.Create(ctx, gdrive("gdrive-2", "tok2"))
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
	if _, err := s.Create(context.Background(), gdrive("g", "super-refresh-token")); err != nil {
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
	s.Create(ctx, gdrive("same", "a"))
	if _, err := s.Create(ctx, gdrive("same", "b")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestUpdateKeepsBlankSecretsAndRenames(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "keep-me"))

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
	a, _ := s.Create(ctx, gdrive("g", "t"))
	_, err := s.Update(ctx, a.ID, Input{Name: "g", Provider: ProviderS3, Config: raw(`{}`)})
	if err == nil {
		t.Fatal("changing provider must fail")
	}
}

func TestDeleteBlockedWhenUsedByJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, gdrive("g", "t"))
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
	a, _ := s.Create(ctx, gdrive("g", "t"))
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
