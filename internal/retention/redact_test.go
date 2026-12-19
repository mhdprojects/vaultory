package retention

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"vaultory/internal/accounts"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

const leakSecret = "p@ss w/rd-SECRET-42"

// leakyProv gagal menghapus dengan pesan yang memuat rahasia akun (mentah dan URL-escaped).
type leakyProv struct{}

func (leakyProv) Test(context.Context) error                             { return nil }
func (leakyProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (leakyProv) Stat(context.Context, string) (storage.Object, error) {
	return storage.Object{}, storage.ErrNotFound
}
func (leakyProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }
func (leakyProv) Delete(context.Context, string) error {
	return errors.New("auth failed for " + leakSecret + " url=https://h/?pw=" + url.QueryEscape(leakSecret))
}

type leakyFactory struct{ buildFails bool }

func (f leakyFactory) Build(context.Context, accounts.Account) (storage.Provider, error) {
	if f.buildFails {
		return nil, errors.New("cannot dial with password " + leakSecret)
	}
	return leakyProv{}, nil
}

func assertNoSecret(t *testing.T, e *env, res Result) {
	t.Helper()
	if len(res.Errors) == 0 {
		t.Fatal("expected errors")
	}
	esc := url.QueryEscape(leakSecret)
	for _, m := range res.Errors {
		if strings.Contains(m, leakSecret) || strings.Contains(m, esc) || strings.Contains(m, "SECRET-42") {
			t.Fatalf("secret leaked in result: %q", m)
		}
		if !strings.Contains(m, "[REDACTED]") {
			t.Fatalf("expected redaction marker: %q", m)
		}
	}
	rows, err := e.db.Query(`SELECT message FROM backup_logs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			t.Fatal(err)
		}
		n++
		if strings.Contains(msg, "SECRET-42") || strings.Contains(msg, esc) {
			t.Fatalf("secret leaked in log: %q", msg)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("expected retention log lines")
	}
}

func TestApplyRedactsAccountSecretsFromDeleteErrors(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	if err := e.svc.accounts.MergeSecrets(context.Background(), e.accID, storage.Secrets{Password: leakSecret}); err != nil {
		t.Fatal(err)
	}
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	e.svc.factory = leakyFactory{}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	assertNoSecret(t, e, res)
}

func TestApplyRedactsAccountSecretsFromBuildErrors(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	if err := e.svc.accounts.MergeSecrets(context.Background(), e.accID, storage.Secrets{Password: leakSecret}); err != nil {
		t.Fatal(err)
	}
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	e.svc.factory = leakyFactory{buildFails: true}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	assertNoSecret(t, e, res)
}
