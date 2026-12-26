package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

func TestPurgeStagingRemovesOnlyOldFinishedArtifacts(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

	mk := func(age time.Duration, finish bool) (id, dir string) {
		store.SetClock(func() time.Time { return now.Add(-age) })
		e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
		store.Claim(ctx)
		dir = filepath.Join(staging, e.ID)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "x.zip"), []byte("z"), 0o644)
		if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(dir, "x.zip")}); err != nil {
			t.Fatal(err)
		}
		if finish {
			store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)
		}
		return e.ID, dir
	}
	oldID, oldDir := mk(10*24*time.Hour, true)
	_, newDir := mk(1*24*time.Hour, true)
	_, runDir := mk(10*24*time.Hour, false) // masih running: jangan disentuh

	n, err := PurgeStaging(ctx, store, staging, 7*24*time.Hour, now, quietLog())
	if err != nil || n != 1 {
		t.Fatalf("purged = %d err=%v", n, err)
	}
	if _, err := os.Stat(oldDir); err == nil {
		t.Fatal("old staged artifact must be removed")
	}
	for _, d := range []string{newDir, runDir} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s must be kept", d)
		}
	}
	if a, _ := store.ArtifactFor(ctx, oldID); a.Staged {
		t.Fatal("staging flag must be cleared")
	}
}

func TestPurgeStagingNeverDeletesOutsideStagingDir(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "precious.txt"), []byte("keep"), 0o644)
	now := time.Now()
	store.SetClock(func() time.Time { return now.Add(-30 * 24 * time.Hour) })
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(outside, "x.zip")}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)

	n, err := PurgeStaging(ctx, store, staging, time.Hour, now, quietLog())
	if err != nil || n != 0 {
		t.Fatalf("purged = %d err=%v", n, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "precious.txt")); err != nil {
		t.Fatal("files outside the staging dir must never be deleted")
	}
	// Referensi tidak boleh dibersihkan diam-diam: file di luar staging bukan milik pembersihan ini.
	if a, _ := store.ArtifactFor(ctx, e.ID); !a.Staged {
		t.Fatal("staging flag must be kept when the path check fails")
	}
	logs, _ := store.Logs(ctx, e.ID, 0, 100)
	for _, l := range logs {
		if strings.Contains(l.Message, "removed") {
			t.Fatalf("must not claim removal: %q", l.Message)
		}
	}
}

// requeueAfterList mensimulasikan retry manual yang terjadi di antara listing dan penghapusan.
type requeueAfterList struct {
	*executions.Store
	t *testing.T
}

func (r requeueAfterList) StagedArtifacts(ctx context.Context) ([]executions.Artifact, error) {
	arts, err := r.Store.StagedArtifacts(ctx)
	for _, a := range arts {
		if err := r.Store.Requeue(ctx, a.ExecutionID); err != nil {
			r.t.Fatalf("requeue: %v", err)
		}
	}
	return arts, err
}

func TestPurgeStagingKeepsArtifactRequeuedAfterListing(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	now := time.Now()
	store.SetClock(func() time.Time { return now.Add(-30 * 24 * time.Hour) })
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	dir := filepath.Join(staging, e.ID)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "x.zip"), []byte("z"), 0o644)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(dir, "x.zip")}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)

	n, err := PurgeStaging(ctx, requeueAfterList{store, t}, staging, time.Hour, now, quietLog())
	if err != nil || n != 0 {
		t.Fatalf("purged = %d err=%v", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.zip")); err != nil {
		t.Fatal("staged artifact of a requeued execution must not be deleted")
	}
	if a, _ := store.ArtifactFor(ctx, e.ID); !a.Staged {
		t.Fatal("staging flag of a requeued execution must be kept")
	}
	if got, _ := store.Get(ctx, e.ID); got.Status != domain.StatusQueued {
		t.Fatalf("status = %s", got.Status)
	}
}

type fakeSweeper struct{ n int }

func (f *fakeSweeper) Sweep(ctx context.Context) (int, error) { f.n++; return 0, nil }

func TestMaintenanceRunOnceCallsAllTasks(t *testing.T) {
	store, _ := poolStore(t)
	sw := &fakeSweeper{}
	purged, pruned := 0, 0
	m := &Maintenance{Exec: store, Retention: sw, StagingDir: t.TempDir(), StagingMaxAge: time.Hour,
		PurgeSessions: func(ctx context.Context) error { purged++; return nil },
		PruneHealth:   func(ctx context.Context) error { pruned++; return nil },
		Log:           quietLog(), Now: time.Now}
	m.RunOnce(context.Background())
	if sw.n != 1 || purged != 1 || pruned != 1 {
		t.Fatalf("sweep=%d sessions=%d health=%d", sw.n, purged, pruned)
	}
}

func TestMaintenanceRunOnceWithoutLoggerDoesNotPanic(t *testing.T) {
	store, _ := poolStore(t)
	m := &Maintenance{Exec: store, StagingDir: t.TempDir(),
		PurgeSessions: func(ctx context.Context) error { return errors.New("sessions unavailable") }}
	m.RunOnce(context.Background())
}

func TestMaintenanceRecoversPanickingTask(t *testing.T) {
	store, _ := poolStore(t)
	pruned := 0
	m := &Maintenance{Exec: store, StagingDir: t.TempDir(), Log: quietLog(),
		PurgeSessions: func(ctx context.Context) error { panic("boom") },
		PruneHealth:   func(ctx context.Context) error { pruned++; return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Run(ctx) // RunOnce dijalankan sekali; panic tidak boleh menjatuhkan proses
	if pruned != 1 {
		t.Fatalf("tasks after a panicking task must still run, pruned=%d", pruned)
	}
}

func TestMaintenanceStagingMaxAgeFnOverridesAndFallsBack(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

	store.SetClock(func() time.Time { return now.Add(-3 * 24 * time.Hour) })
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	dir := filepath.Join(staging, e.ID)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "x.zip"), []byte("z"), 0o644)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(dir, "x.zip")}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)

	days := 7 * 24 * time.Hour
	m := &Maintenance{Exec: store, StagingDir: staging, Log: quietLog(), Now: func() time.Time { return now },
		StagingMaxAgeFn: func(context.Context) time.Duration { return days }}
	m.RunOnce(ctx)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("3-day-old artifact must be kept with 7-day retention")
	}
	days = 2 * 24 * time.Hour // diubah dari UI: berlaku di siklus berikutnya tanpa restart
	m.RunOnce(ctx)
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("artifact must be purged after retention shortened to 2 days")
	}
}
