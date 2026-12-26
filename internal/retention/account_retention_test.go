package retention

import (
	"context"
	"sort"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
)

// setAccountDays mengatur retensi akun e.accID lewat store (seperti yang dilakukan UI).
func (e *env) setAccountDays(t *testing.T, accID string, days int) {
	t.Helper()
	a, err := e.svc.accounts.Get(context.Background(), accID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.accounts.Update(context.Background(), accID, accounts.Input{
		Name: a.Name, Provider: a.Provider, Config: a.Config, RetentionDays: &days}); err != nil {
		t.Fatal(err)
	}
}

// addBackupMulti: satu eksekusi sukses dengan satu objek di tiap akun (key sama), daysAgo hari lalu.
func (e *env) addBackupMulti(t *testing.T, key string, daysAgo int, accIDs ...string) {
	t.Helper()
	ctx := context.Background()
	e.exec.SetClock(func() time.Time { return e.svc.now().AddDate(0, 0, -daysAgo) })
	ex, err := e.exec.Enqueue(ctx, e.jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	e.exec.Claim(ctx)
	var specs []executions.DestSpec
	for _, id := range accIDs {
		specs = append(specs, executions.DestSpec{AccountID: id, ObjectKey: key})
	}
	e.exec.CreateDestinations(ctx, ex.ID, specs)
	ds, _ := e.exec.Destinations(ctx, ex.ID)
	for _, d := range ds {
		e.exec.MarkDestUploading(ctx, d.ID)
		e.exec.MarkDestSucceeded(ctx, d.ID, 1)
	}
	e.exec.Finish(ctx, ex.ID, domain.StatusSucceeded, "", 0, 0)
}

func sorted(s []string) []string { c := append([]string(nil), s...); sort.Strings(c); return c }

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAccountRetentionDeletesOlderThanDaysWithoutJobPolicy(t *testing.T) {
	e := newEnv(t, jobs.Input{}) // job tanpa kebijakan sendiri
	e.setAccountDays(t, e.accID, 7)
	for k, d := range map[string]int{"d0": 0, "d1": 1, "d5": 5, "d8": 8, "d20": 20} {
		e.addBackup(t, k, d)
	}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := sorted(*e.deleted); !equal(got, []string{"d20", "d8"}) {
		t.Fatalf("deleted = %v, want [d20 d8]", got)
	}
}

func TestAccountRetentionAlwaysKeepsNewestBackup(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	e.setAccountDays(t, e.accID, 7)
	e.addBackup(t, "old10", 10)
	e.addBackup(t, "old20", 20)
	if _, err := e.svc.Apply(context.Background(), e.jobID); err != nil {
		t.Fatal(err)
	}
	if got := *e.deleted; !equal(got, []string{"old20"}) {
		t.Fatalf("deleted = %v: the newest backup must survive even when older than retention", got)
	}
}

func TestAccountRetentionZeroDisablesDeletion(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	e.setAccountDays(t, e.accID, 0)
	e.addBackup(t, "a", 100)
	e.addBackup(t, "b", 200)
	if res, err := e.svc.Apply(context.Background(), e.jobID); err != nil || res.Deleted != 0 || len(*e.deleted) != 0 {
		t.Fatalf("0 must never delete: %+v %v %v", res, err, *e.deleted)
	}
}

func TestJobKeepDaysOverridesAccountRetention(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepDays: keep(30)})
	e.setAccountDays(t, e.accID, 7)
	e.addBackup(t, "d1", 1)
	e.addBackup(t, "d8", 8)
	e.addBackup(t, "d20", 20)
	e.addBackup(t, "d40", 40)
	if _, err := e.svc.Apply(context.Background(), e.jobID); err != nil {
		t.Fatal(err)
	}
	if got := *e.deleted; !equal(got, []string{"d40"}) {
		t.Fatalf("deleted = %v, want only d40 (job keep_days=30 beats account 7)", got)
	}
}

func TestJobKeepLastCombinesWithAccountRetention(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(2)})
	e.setAccountDays(t, e.accID, 7)
	for i, k := range []string{"k0", "k1", "k2", "k3"} { // semua dalam 7 hari: hanya keep_last yang memangkas
		e.addBackup(t, k, i)
	}
	e.addBackup(t, "k9", 9) // di luar 7 hari: ikut terhapus karena umur
	if _, err := e.svc.Apply(context.Background(), e.jobID); err != nil {
		t.Fatal(err)
	}
	if got := sorted(*e.deleted); !equal(got, []string{"k2", "k3", "k9"}) {
		t.Fatalf("deleted = %v, want [k2 k3 k9]", got)
	}
}

func TestDifferentRetentionPerAccount(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	second, err := e.svc.accounts.Create(context.Background(), accounts.Input{Name: "second", Provider: accounts.ProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	e.setAccountDays(t, e.accID, 7)
	e.setAccountDays(t, second.ID, 30)
	e.addBackupMulti(t, "new", 0, e.accID, second.ID)
	e.addBackupMulti(t, "d10", 10, e.accID, second.ID) // >7 dan <30
	e.addBackupMulti(t, "d40", 40, e.accID, second.ID) // >30
	cands, err := e.svc.Preview(context.Background(), e.jobID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, c := range cands {
		got[c.AccountName] = append(got[c.AccountName], c.ObjectKey)
	}
	if !equal(sorted(got["local"]), []string{"d10", "d40"}) || !equal(got["second"], []string{"d40"}) {
		t.Fatalf("per-account candidates = %v", got)
	}
}

func TestSweepCoversJobsWithoutOwnPolicyWhenAccountHasRetention(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	e.setAccountDays(t, e.accID, 7)
	e.addBackup(t, "new", 0)
	e.addBackup(t, "old", 15)
	n, err := e.svc.Sweep(context.Background())
	if err != nil || n != 1 || !equal(*e.deleted, []string{"old"}) {
		t.Fatalf("sweep n=%d err=%v deleted=%v", n, err, *e.deleted)
	}
}

func TestEffectivePolicy(t *testing.T) {
	if p := effectivePolicy(Policy{}, 0); p.Active() {
		t.Fatal("no job policy and account 0 must be inactive")
	}
	if d, ok := effectivePolicy(Policy{}, 7).keepDays(); !ok || d != 7 {
		t.Fatalf("account days must become keep_days: %d %v", d, ok)
	}
	if d, ok := effectivePolicy(Policy{KeepDays: keep(30)}, 7).keepDays(); !ok || d != 30 {
		t.Fatalf("job keep_days must win: %d %v", d, ok)
	}
	if l, ok := effectivePolicy(Policy{KeepLast: keep(3)}, 7).keepLast(); !ok || l != 3 {
		t.Fatalf("keep_last must pass through: %d %v", l, ok)
	}
}
