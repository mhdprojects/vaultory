package worker

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

func TestRecoverRequeuesInterruptedWithStagedArtifactOnly(t *testing.T) {
	store, db := poolStore(t)
	ctx := context.Background()
	db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES('a1','acc','local','x','x')`)
	// Requeue memeriksa allow_overlap milik job (default 0); C yang queued akan memblokir requeue A bila overlap dilarang.
	if _, err := db.Exec(`UPDATE backup_jobs SET allow_overlap=1 WHERE id='j1'`); err != nil {
		t.Fatal(err)
	}

	// A: running dengan artifact + destinasi pending → harus di-requeue
	a, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: a.ID, FileName: "a.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: "/stage/a.zip"}); err != nil {
		t.Fatal(err)
	}
	store.CreateDestinations(ctx, a.ID, []executions.DestSpec{{AccountID: "a1", ObjectKey: "k"}})

	// B: running tanpa artifact (mati saat dump) → tetap interrupted, tidak dijalankan ulang
	b, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)

	// C: queued → tidak disentuh
	c, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)

	n, err := Recover(ctx, store, time.Now(), quietLog())
	if err != nil || n != 1 {
		t.Fatalf("requeued = %d err=%v", n, err)
	}
	ga, _ := store.Get(ctx, a.ID)
	gb, _ := store.Get(ctx, b.ID)
	gc, _ := store.Get(ctx, c.ID)
	if ga.Status != domain.StatusQueued || gb.Status != domain.StatusInterrupted || gc.Status != domain.StatusQueued {
		t.Fatalf("a=%s b=%s c=%s", ga.Status, gb.Status, gc.Status)
	}
}

func TestRecoverPicksUpRecentlyInterruptedFromGracefulShutdown(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	a, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: a.ID, FileName: "a.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: "/stage/a.zip"}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, a.ID, domain.StatusInterrupted, "shutdown", 0, 0) // shutdown yang rapi

	n, err := Recover(ctx, store, time.Now(), quietLog())
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got, _ := store.Get(ctx, a.ID); got.Status != domain.StatusQueued {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestRecoverLeavesInterruptedWhenJobForbidsOverlap(t *testing.T) {
	store, _ := poolStore(t) // allow_overlap default 0
	ctx := context.Background()
	a, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: a.ID, FileName: "a.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: "/stage/a.zip"}); err != nil {
		t.Fatal(err)
	}
	c, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true) // sudah ada eksekusi queued untuk job ini

	n, err := Recover(ctx, store, time.Now(), quietLog())
	if err != nil || n != 0 {
		t.Fatalf("requeued = %d err=%v", n, err)
	}
	ga, _ := store.Get(ctx, a.ID)
	gc, _ := store.Get(ctx, c.ID)
	if ga.Status != domain.StatusInterrupted || gc.Status != domain.StatusQueued {
		t.Fatalf("a=%s c=%s", ga.Status, gc.Status)
	}
}
