package retention

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

type fakeProv struct {
	deleted  *[]string
	failKey  string
	notFound bool
}

func (f fakeProv) Test(context.Context) error                           { return nil }
func (fakeProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (fakeProv) Stat(context.Context, string) (storage.Object, error) {
	return storage.Object{}, storage.ErrNotFound
}
func (f fakeProv) Delete(_ context.Context, key string) error {
	if f.notFound {
		return storage.ErrNotFound
	}
	if key == f.failKey {
		return errors.New("provider down")
	}
	*f.deleted = append(*f.deleted, key)
	return nil
}
func (fakeProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }

type fakeFactory struct{ prov fakeProv }

func (f fakeFactory) Build(context.Context, accounts.Account) (storage.Provider, error) {
	return f.prov, nil
}

type env struct {
	svc     *Service
	exec    *executions.Store
	jobsS   *jobs.Store
	db      *sql.DB
	deleted *[]string
	jobID   string
	accID   string
}

func newEnv(t *testing.T, policy jobs.Input) *env {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{4}, 32))
	accStore := accounts.NewStore(db, box)
	// retensi akun dinonaktifkan di helper ini agar test lama hanya menguji kebijakan job; lihat account_retention_test.go
	off := 0
	acc, err := accStore.Create(context.Background(), accounts.Input{Name: "local", Provider: accounts.ProviderLocal, RetentionDays: &off})
	if err != nil {
		t.Fatal(err)
	}
	jobsS := jobs.NewStore(db)
	policy.Name = "Docs"
	policy.Type = jobs.TypeFiles
	cfg, _ := json.Marshal(map[string]any{"paths": []string{t.TempDir()}})
	policy.FilesConfig = cfg
	policy.Destinations = []jobs.Destination{{AccountID: acc.ID}}
	job, err := jobsS.Create(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	deleted := &[]string{}
	execS := executions.NewStore(db)
	svc := NewService(execS, jobsS, accStore, fakeFactory{fakeProv{deleted: deleted}})
	return &env{svc: svc, exec: execS, jobsS: jobsS, db: db, deleted: deleted, jobID: job.ID, accID: acc.ID}
}

// addBackup membuat eksekusi sukses ke satu destinasi dengan key tertentu, "daysAgo" hari sebelum now.
func (e *env) addBackup(t *testing.T, key string, daysAgo int) {
	t.Helper()
	ctx := context.Background()
	e.exec.SetClock(func() time.Time { return e.svc.now().AddDate(0, 0, -daysAgo) })
	ex, err := e.exec.Enqueue(ctx, e.jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	e.exec.Claim(ctx)
	e.exec.CreateDestinations(ctx, ex.ID, []executions.DestSpec{{AccountID: e.accID, ObjectKey: key}})
	d, _ := e.exec.Destinations(ctx, ex.ID)
	e.exec.MarkDestUploading(ctx, d[0].ID)
	e.exec.MarkDestSucceeded(ctx, d[0].ID, 1)
	e.exec.Finish(ctx, ex.ID, domain.StatusSucceeded, "", 0, 0)
}

func keep(n int) *int { return &n }

func TestPreviewDoesNotDelete(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(2)})
	for i, k := range []string{"k0", "k1", "k2", "k3"} {
		e.addBackup(t, k, i)
	}
	cands, err := e.svc.Preview(context.Background(), e.jobID)
	if err != nil || len(cands) != 2 || cands[0].ObjectKey != "k3" || cands[1].ObjectKey != "k2" || cands[0].AccountName != "local" {
		t.Fatalf("%+v %v", cands, err)
	}
	if len(*e.deleted) != 0 {
		t.Fatal("preview must not delete")
	}
}

func TestApplyDeletesAndMarksAndLogs(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(2)})
	for i, k := range []string{"k0", "k1", "k2", "k3"} {
		e.addBackup(t, k, i)
	}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 2 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(*e.deleted) != 2 {
		t.Fatalf("deleted = %v", *e.deleted)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 {
		t.Fatalf("remaining objects = %d", len(left))
	}
	logged := 0
	rows, err := e.db.Query(`SELECT count(*) FROM backup_logs WHERE message LIKE 'retention deleted %'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	rows.Next()
	rows.Scan(&logged)
	if logged != 2 {
		t.Fatalf("retention logs = %d, want 2", logged)
	}
	cands, _ := e.svc.Preview(context.Background(), e.jobID)
	if len(cands) != 0 {
		t.Fatalf("nothing left to delete, got %+v", cands)
	}
}

func TestApplyContinuesAfterProviderError(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	for i, k := range []string{"k0", "k1", "k2"} {
		e.addBackup(t, k, i)
	}
	e.svc.factory = fakeFactory{fakeProv{deleted: e.deleted, failKey: "k1"}}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || len(res.Errors) != 1 {
		t.Fatalf("%+v", res)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 { // k0 (dilindungi) dan k1 (gagal dihapus, tetap tercatat)
		t.Fatalf("remaining = %d", len(left))
	}
}

func TestNoPolicyDoesNothing(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 100)
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSweepAppliesToAllJobsWithPolicy(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepDays: keep(10)})
	e.addBackup(t, "fresh", 0)
	e.addBackup(t, "stale", 20)
	total, err := e.svc.Sweep(context.Background())
	if err != nil || total != 1 {
		t.Fatalf("total = %d err=%v", total, err)
	}
	if len(*e.deleted) != 1 || (*e.deleted)[0] != "stale" {
		t.Fatalf("deleted = %v", *e.deleted)
	}
}
