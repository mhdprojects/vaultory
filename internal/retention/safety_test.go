package retention

import (
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

// recProv mencatat setiap Delete (thread-safe); blockKey memblokir sampai ctx selesai.
type recProv struct {
	mu       *sync.Mutex
	calls    *[]string
	tag      string
	blockKey string
	delay    time.Duration
}

func (recProv) Test(context.Context) error                             { return nil }
func (recProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (recProv) Stat(context.Context, string) (storage.Object, error) {
	return storage.Object{}, storage.ErrNotFound
}
func (recProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }
func (p recProv) Delete(ctx context.Context, key string) error {
	if p.blockKey != "" && key == p.blockKey {
		<-ctx.Done()
		return ctx.Err()
	}
	if p.delay > 0 {
		time.Sleep(p.delay)
	}
	p.mu.Lock()
	*p.calls = append(*p.calls, p.tag+"|"+key)
	p.mu.Unlock()
	return nil
}

type recFactory struct {
	mu       sync.Mutex
	calls    []string
	blockKey string
	delay    time.Duration
}

func (f *recFactory) Build(_ context.Context, a accounts.Account) (storage.Provider, error) {
	return recProv{mu: &f.mu, calls: &f.calls, tag: a.Name, blockKey: f.blockKey, delay: f.delay}, nil
}

func (f *recFactory) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.calls...)
	sort.Strings(out)
	return out
}

func (f *recFactory) count(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == s {
			n++
		}
	}
	return n
}

func (e *env) newAccount(t *testing.T, name string) string {
	t.Helper()
	a, err := e.svc.accounts.Create(context.Background(), accounts.Input{Name: name, Provider: accounts.ProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// addExec membuat satu eksekusi (status akhir execStatus) dengan satu destinasi pada state tertentu.
func (e *env) addExec(t *testing.T, accID, key string, daysAgo int, execStatus domain.Status, dest string) {
	t.Helper()
	ctx := context.Background()
	e.exec.SetClock(func() time.Time { return e.svc.now().AddDate(0, 0, -daysAgo) })
	ex, err := e.exec.Enqueue(ctx, e.jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.exec.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(e.exec.CreateDestinations(ctx, ex.ID, []executions.DestSpec{{AccountID: accID, ObjectKey: key}}))
	d, _ := e.exec.Destinations(ctx, ex.ID)
	switch dest {
	case "succeeded":
		must(e.exec.MarkDestUploading(ctx, d[0].ID))
		must(e.exec.MarkDestSucceeded(ctx, d[0].ID, 1))
	case "failed":
		must(e.exec.MarkDestUploading(ctx, d[0].ID))
		must(e.exec.MarkDestFailed(ctx, d[0].ID, "boom", nil))
	case "skipped":
		must(e.exec.MarkDestSkipped(ctx, d[0].ID, "cancel"))
	case "uploading":
		must(e.exec.MarkDestUploading(ctx, d[0].ID))
	case "pending":
	}
	must(e.exec.Finish(ctx, ex.ID, execStatus, "", 0, 0))
}

func TestDeletionsNeverCrossAccounts(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{}
	e.svc.factory = f
	accB := e.newAccount(t, "other")
	e.addExec(t, e.accID, "a-new", 0, domain.StatusSucceeded, "succeeded")
	e.addExec(t, e.accID, "a-old", 5, domain.StatusSucceeded, "succeeded")
	e.addExec(t, accB, "b-new", 30, domain.StatusSucceeded, "succeeded")
	e.addExec(t, accB, "b-old", 40, domain.StatusSucceeded, "succeeded")
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 2 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := fmt.Sprint(f.got()); got != "[local|a-old other|b-old]" {
		t.Fatalf("deleted %v", got)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 {
		t.Fatalf("left = %d", len(left))
	}
}

func TestMixedHistoryProtectsNewestSucceeded(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{}
	e.svc.factory = f
	e.addExec(t, e.accID, "ok-old", 12, domain.StatusSucceeded, "succeeded")
	e.addExec(t, e.accID, "ok-new", 8, domain.StatusSucceeded, "succeeded")
	e.addExec(t, e.accID, "x-failed", 6, domain.StatusFailed, "failed")
	e.addExec(t, e.accID, "x-skipped", 5, domain.StatusCancelled, "skipped")
	e.addExec(t, e.accID, "x-pending", 4, domain.StatusInterrupted, "pending")
	e.addExec(t, e.accID, "x-uploading", 3, domain.StatusInterrupted, "uploading")
	e.addExec(t, e.accID, "x-partial", 2, domain.StatusPartial, "failed")
	e.addExec(t, e.accID, "x-failed2", 1, domain.StatusFailed, "failed")
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 1 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := fmt.Sprint(f.got()); got != "[local|ok-old]" {
		t.Fatalf("deleted %v", got)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 1 || left[0].ObjectKey != "ok-new" {
		t.Fatalf("left = %+v", left)
	}
	// Apply kedua tidak menghapus apa pun lagi: salinan sukses terakhir dilindungi.
	res, err = e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 || len(f.got()) != 1 {
		t.Fatalf("%+v %v %v", res, err, f.got())
	}
}

func TestAlreadyDeletedDestinationExcluded(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{}
	e.svc.factory = f
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	e.addBackup(t, "k2", 2)
	objs, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	for _, o := range objs {
		if o.ObjectKey == "k1" {
			if err := e.exec.MarkDestDeleted(context.Background(), o.DestID); err != nil {
				t.Fatal(err)
			}
		}
	}
	cands, _ := e.svc.Preview(context.Background(), e.jobID)
	if len(cands) != 1 || cands[0].ObjectKey != "k2" {
		t.Fatalf("%+v", cands)
	}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 1 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := fmt.Sprint(f.got()); got != "[local|k2]" {
		t.Fatalf("deleted %v", got)
	}
}

func TestApplyCapsAt500OldestFirst(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{}
	e.svc.factory = f
	const n = 520
	for i := 0; i < n; i++ {
		e.addBackup(t, fmt.Sprintf("k%d", i), i) // k0 terbaru
	}
	plan, err := e.svc.PreviewPlan(context.Background(), e.jobID)
	if err != nil || plan.Total != n-1 || !plan.Truncated || plan.Limit != maxDeletesPerRun || len(plan.Candidates) != n-1 {
		t.Fatalf("plan total=%d trunc=%v limit=%d len=%d err=%v", plan.Total, plan.Truncated, plan.Limit, len(plan.Candidates), err)
	}
	if plan.Candidates[0].ObjectKey != fmt.Sprintf("k%d", n-1) {
		t.Fatalf("preview must be oldest-first, got %s", plan.Candidates[0].ObjectKey)
	}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 500 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if f.count("local|k0") != 0 || f.count(fmt.Sprintf("local|k%d", n-1)) != 1 || f.count("local|k20") != 1 || f.count("local|k19") != 0 {
		t.Fatal("must delete oldest 500 (k20..k519) and keep newer")
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 20 {
		t.Fatalf("left = %d", len(left))
	}
	res, err = e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 19 {
		t.Fatalf("second apply %+v %v", res, err)
	}
	left, _ = e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 1 || left[0].ObjectKey != "k0" {
		t.Fatalf("left = %+v", left)
	}
	if plan, _ := e.svc.PreviewPlan(context.Background(), e.jobID); plan.Truncated || plan.Total != 0 {
		t.Fatalf("%+v", plan)
	}
}

func TestConcurrentApplySerializedPerJob(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{delay: 5 * time.Millisecond}
	e.svc.factory = f
	const n = 12
	for i := 0; i < n; i++ {
		e.addBackup(t, fmt.Sprintf("k%d", i), i)
	}
	var wg sync.WaitGroup
	results := make([]Result, 3)
	errs := make([]error, 3)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = e.svc.Apply(context.Background(), e.jobID)
		}(i)
	}
	wg.Wait()
	total := 0
	for i, r := range results {
		if errs[i] != nil || len(r.Errors) != 0 {
			t.Fatalf("apply %d: %+v %v", i, r, errs[i])
		}
		total += r.Deleted
	}
	if total != n-1 {
		t.Fatalf("total deleted = %d", total)
	}
	for i := 1; i < n; i++ {
		if c := f.count(fmt.Sprintf("local|k%d", i)); c != 1 {
			t.Fatalf("k%d remote deleted %d times", i, c)
		}
	}
	if f.count("local|k0") != 0 {
		t.Fatal("newest deleted")
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 1 {
		t.Fatalf("left = %d", len(left))
	}
}

func TestDeleteTimeoutRecordsErrorAndContinues(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	f := &recFactory{blockKey: "k2"}
	e.svc.factory = f
	e.svc.deleteTimeout = 30 * time.Millisecond
	for i := 0; i < 4; i++ {
		e.addBackup(t, fmt.Sprintf("k%d", i), i)
	}
	start := time.Now()
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout not enforced")
	}
	if res.Deleted != 2 || len(res.Errors) != 1 {
		t.Fatalf("%+v", res)
	}
	if fmt.Sprint(f.got()) != "[local|k1 local|k3]" {
		t.Fatalf("deleted %v", f.got())
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	keys := map[string]bool{}
	for _, o := range left {
		keys[o.ObjectKey] = true
	}
	if len(left) != 2 || !keys["k0"] || !keys["k2"] {
		t.Fatalf("k2 must stay recorded: %+v", left)
	}
}
