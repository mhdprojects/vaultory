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
)

func TestSucceedsOnAllDestinationsAndCleansStaging(t *testing.T) {
	e := newEnv(t, 0)
	job := e.filesJob(t, "Docs Backup", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)

	got := e.status(t, x.ID)
	if got.Status != domain.StatusSucceeded || got.Error != "" || got.FilesCount != 2 || got.BytesProcessed != 10 {
		t.Fatalf("%+v", got)
	}
	key := "bk/docs-backup/docs-backup-20260102-030405.zip"
	for i := range e.dirs {
		if c := fileContent(t, filepath.Join(e.dirs[i], filepath.FromSlash(key))); c != "ZIPDATA:Docs Backup" {
			t.Errorf("destination %d content = %q", i, c)
		}
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after full success")
	}
	art, _ := e.exec.ArtifactFor(context.Background(), x.ID)
	if art.Staged {
		t.Fatal("artifact must be marked as not staged")
	}
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	for _, d := range dests {
		if d.Status != domain.DestSucceeded || d.Attempts != 1 || d.BytesUploaded != art.SizeBytes {
			t.Errorf("destination %+v", d)
		}
	}
	if len(e.ret.calls) != 1 || e.ret.calls[0] != job.ID {
		t.Fatalf("retention calls = %v", e.ret.calls)
	}
	if len(e.pub.events) == 0 {
		t.Fatal("events must be published")
	}
}

func TestPartialThenRetryUploadReusesArtifactWithoutRebuild(t *testing.T) {
	e := newEnv(t, 1)
	ctx := context.Background()
	e.fac.fail[e.acc[1].ID] = errors.New("quota exceeded")
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)

	got := e.status(t, x.ID)
	if got.Status != domain.StatusPartial || !strings.Contains(got.Error, "1 of 2 destinations failed") || !strings.Contains(got.Error, "local-2") {
		t.Fatalf("%+v", got)
	}
	dests, _ := e.exec.Destinations(ctx, x.ID)
	if dests[0].Status != domain.DestSucceeded || dests[1].Status != domain.DestFailed ||
		dests[1].Attempts != 2 || dests[1].NextRetryAt != nil || dests[1].Error != "quota exceeded" {
		t.Fatalf("%+v", dests)
	}
	if len(e.sleeps) != 1 {
		t.Fatalf("one retry wait expected, sleeps=%v", e.sleeps)
	}
	if art, _ := e.exec.ArtifactFor(ctx, x.ID); !art.Staged {
		t.Fatal("artifact must stay staged while a destination is failed")
	}
	if len(e.ret.calls) != 1 {
		t.Fatalf("retention should still run after partial success: %v", e.ret.calls)
	}

	// perbaiki masalah, retry upload manual
	delete(e.fac.fail, e.acc[1].ID)
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)

	got = e.status(t, x.ID)
	if got.Status != domain.StatusSucceeded {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 1 {
		t.Fatalf("artifact must not be rebuilt, builder called %d times", e.fb.fCalls)
	}
	if e.fac.uploads[e.acc[0].ID] != 1 {
		t.Fatalf("successful destination must not be re-uploaded, uploads = %d", e.fac.uploads[e.acc[0].ID])
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after the retry completes everything")
	}
}

func TestAllDestinationsFailMeansFailedAndKeepsArtifact(t *testing.T) {
	e := newEnv(t, 0)
	e.fac.fail[e.acc[0].ID] = errors.New("down")
	e.fac.fail[e.acc[1].ID] = errors.New("down")
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || got.Error != "all destinations failed" {
		t.Fatalf("%+v", got)
	}
	if art, _ := e.exec.ArtifactFor(context.Background(), x.ID); !art.Staged {
		t.Fatal("artifact must be kept for retry")
	}
	if len(e.ret.calls) != 0 {
		t.Fatal("retention must not run when nothing was uploaded")
	}
}

func TestRetrySchedulesBackoffBetweenAttempts(t *testing.T) {
	e := newEnv(t, 3)
	e.fac.fail[e.acc[0].ID] = errors.New("flaky")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	// 4 percobaan total → 3 jeda: 30s, 60s, 120s (jitter netral)
	if len(e.sleeps) != 3 || e.sleeps[0].Seconds() != 30 || e.sleeps[1].Seconds() != 60 || e.sleeps[2].Seconds() != 120 {
		t.Fatalf("sleeps = %v", e.sleeps)
	}
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	if dests[0].Attempts != 4 {
		t.Fatalf("attempts = %d", dests[0].Attempts)
	}
}

func TestProviderErrorsAreRedactedFromStoredMessages(t *testing.T) {
	e := newEnv(t, 0)
	e.fac.fail[e.acc[0].ID] = errors.New("auth failed for password TOPSECRET1 on host")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	if strings.Contains(dests[0].Error, "TOPSECRET1") || !strings.Contains(dests[0].Error, "auth failed") {
		t.Fatalf("destination error = %q", dests[0].Error)
	}
	logs, _ := e.exec.Logs(context.Background(), x.ID, 0, 200)
	for _, l := range logs {
		if strings.Contains(l.Message, "TOPSECRET1") {
			t.Fatalf("secret leaked in log: %q", l.Message)
		}
	}
}

func TestMissingStagedFileFailsWithoutRebuild(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	e.fac.fail[e.acc[0].ID] = errors.New("down")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)
	art, _ := e.exec.ArtifactFor(ctx, x.ID)
	os.Remove(art.StagingPath)
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || !strings.Contains(got.Error, "no longer available") {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 1 {
		t.Fatalf("must not rebuild, calls = %d", e.fb.fCalls)
	}
}

func TestUserCancelDuringUploadMarksCancelledAndCleans(t *testing.T) {
	e := newEnv(t, 3)
	ctx := context.Background()
	e.fac.mu.Lock()
	e.fac.block[e.acc[1].ID] = true
	e.fac.mu.Unlock()
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() { e.r.Run(rctx, x); close(done) }()
	waitFor(t, "first destination to succeed and second to start uploading", func() bool {
		d, _ := e.exec.Destinations(ctx, x.ID)
		return len(d) == 2 && d[0].Status == domain.DestSucceeded && d[1].Status == domain.DestUploading
	})
	cancel(ErrCancelled)
	<-done

	got := e.status(t, x.ID)
	if got.Status != domain.StatusCancelled {
		t.Fatalf("%+v", got)
	}
	dests, _ := e.exec.Destinations(ctx, x.ID)
	if dests[0].Status != domain.DestSucceeded || dests[1].Status != domain.DestSkipped {
		t.Fatalf("%+v", dests)
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after user cancel")
	}
}

func TestShutdownMarksInterruptedAndKeepsStagingForResume(t *testing.T) {
	e := newEnv(t, 3)
	ctx := context.Background()
	e.fac.mu.Lock()
	e.fac.block[e.acc[0].ID] = true
	e.fac.mu.Unlock()
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancel(ctx) // pembatalan biasa = shutdown
	done := make(chan struct{})
	go func() { e.r.Run(rctx, x); close(done) }()
	waitFor(t, "destination uploading", func() bool {
		d, _ := e.exec.Destinations(ctx, x.ID)
		return len(d) == 1 && d[0].Status == domain.DestUploading
	})
	cancel()
	<-done

	if got := e.status(t, x.ID); got.Status != domain.StatusInterrupted {
		t.Fatalf("%+v", got)
	}
	if art, _ := e.exec.ArtifactFor(ctx, x.ID); !art.Staged {
		t.Fatal("artifact must remain staged for resume")
	}
	// requeue lalu lanjutkan tanpa dump ulang
	e.fac.mu.Lock()
	e.fac.block[e.acc[0].ID] = false
	e.fac.mu.Unlock()
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)
	if got := e.status(t, x.ID); got.Status != domain.StatusSucceeded || e.fb.fCalls != 1 {
		t.Fatalf("%+v builderCalls=%d", got, e.fb.fCalls)
	}
}

// failDestWrites memasang trigger SQLite yang membuat setiap perpindahan destinasi ke status tertentu gagal,
// meniru penulisan state yang gagal terus-menerus (mis. disk penuh). Mengembalikan fungsi untuk melepasnya.
func failDestWrites(t *testing.T, e *env, status string) func() {
	t.Helper()
	name := "fail_dest_" + status
	if _, err := e.db.Exec(`CREATE TRIGGER ` + name + ` BEFORE UPDATE OF status ON execution_destinations
		WHEN NEW.status = '` + status + `' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := e.db.Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUploadStopsWhenDestinationStateCannotBeRecorded(t *testing.T) {
	cases := []struct {
		name       string
		failStatus string
		provFails  bool
		maxUploads int
	}{
		{"mark uploading fails", "uploading", false, 0},
		{"mark succeeded fails", "succeeded", false, 1},
		{"mark failed fails", "failed", true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 3)
			ctx := context.Background()
			if tc.provFails {
				e.fac.fail[e.acc[0].ID] = errors.New("down")
			}
			job := e.filesJob(t, "Docs", e.acc[0])
			x := e.claim(t, job.ID)
			release := failDestWrites(t, e, tc.failStatus)

			done := make(chan struct{})
			go func() { e.r.Run(ctx, x); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				e.fac.mu.Lock()
				n := e.fac.uploads[e.acc[0].ID]
				e.fac.mu.Unlock()
				t.Fatalf("Run did not terminate; uploads so far = %d", n)
			}

			e.fac.mu.Lock()
			uploads := e.fac.uploads[e.acc[0].ID]
			e.fac.mu.Unlock()
			if uploads > tc.maxUploads {
				t.Fatalf("uploads = %d, want at most %d", uploads, tc.maxUploads)
			}
			got := e.status(t, x.ID)
			if got.Status != domain.StatusFailed && got.Status != domain.StatusPartial {
				t.Fatalf("%+v", got)
			}
			art, _ := e.exec.ArtifactFor(ctx, x.ID)
			if art == nil || !art.Staged || !fileExists(art.StagingPath) {
				t.Fatalf("artifact must stay staged: %+v", art)
			}
			logs, _ := e.exec.Logs(ctx, x.ID, 0, 500)
			found := false
			for _, l := range logs {
				if strings.Contains(l.Message, "cannot record upload state; stopping") {
					found = true
				}
			}
			if !found {
				t.Fatal("expected 'cannot record upload state; stopping' in execution log")
			}

			// setelah masalah penyimpanan teratasi, retry manual tetap bisa menyelesaikan upload
			release()
			delete(e.fac.fail, e.acc[0].ID)
			if err := e.exec.Requeue(ctx, x.ID); err != nil {
				t.Fatal(err)
			}
			c, _ := e.exec.Claim(ctx)
			e.r.Run(ctx, *c)
			if got := e.status(t, x.ID); got.Status != domain.StatusSucceeded {
				t.Fatalf("after retry: %+v", got)
			}
		})
	}
}
