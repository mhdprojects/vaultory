package executions

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"vaultory/internal/domain"
)

var sum64 = strings.Repeat("ab", 32)

func seedAccounts(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, a := range [][2]string{{"a1", "gdrive-1"}, {"a2", "gdrive-2"}} {
		if _, err := db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?,'gdrive','x','x')`, a[0], a[1]); err != nil {
			t.Fatal(err)
		}
	}
}

func runningExec(t *testing.T, s *Store, job string) Execution {
	t.Helper()
	ctx := context.Background()
	e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Claim(ctx)
	if c == nil || c.ID != e.ID {
		t.Fatalf("claimed %+v", c)
	}
	return e
}

func art(execID string) Artifact {
	return Artifact{ExecutionID: execID, FileName: "x.zip", SizeBytes: 123, SHA256: sum64, StagingPath: "/staging/e/x.zip"}
}

func TestArtifactSaveAndClear(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	if a, err := s.ArtifactFor(ctx, e.ID); err != nil || a != nil {
		t.Fatalf("no artifact yet: %v %v", a, err)
	}
	saved, err := s.SaveArtifact(ctx, art(e.ID))
	if err != nil || saved.ID == "" {
		t.Fatalf("save: %+v %v", saved, err)
	}
	got, _ := s.ArtifactFor(ctx, e.ID)
	if got == nil || got.SHA256 != sum64 || got.StagingPath != "/staging/e/x.zip" || !got.Staged {
		t.Fatalf("%+v", got)
	}
	if err := s.ClearStaging(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearStaging(ctx, e.ID); err != nil {
		t.Fatalf("ClearStaging must be idempotent: %v", err)
	}
	got, _ = s.ArtifactFor(ctx, e.ID)
	if got.StagingPath != "" || got.Staged {
		t.Fatalf("staging not cleared: %+v", got)
	}
	if err := s.ClearStaging(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestSaveArtifactValidationAndConflict(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	bad := []Artifact{
		{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: "h", StagingPath: "/p"},
		{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: strings.Repeat("g", 64), StagingPath: "/p"},
		{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: -1, SHA256: sum64},
		{ExecutionID: e.ID, FileName: "", SizeBytes: 1, SHA256: sum64},
		{ExecutionID: e.ID, FileName: "../x.zip", SizeBytes: 1, SHA256: sum64},
		{ExecutionID: e.ID, FileName: `a\x.zip`, SizeBytes: 1, SHA256: sum64},
		{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: sum64, StagingPath: "/p\x00q"},
		{ExecutionID: "", FileName: "x.zip", SizeBytes: 1, SHA256: sum64},
	}
	for i, a := range bad {
		if _, err := s.SaveArtifact(ctx, a); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("case %d: want ErrInvalidInput, got %v", i, err)
		}
	}
	if _, err := s.SaveArtifact(ctx, art("missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown execution: %v", err)
	}
	up := art(e.ID)
	up.SHA256 = strings.ToUpper(sum64)
	saved, err := s.SaveArtifact(ctx, up)
	if err != nil || saved.SHA256 != sum64 {
		t.Fatalf("uppercase hex must be normalized: %+v %v", saved, err)
	}
	if _, err := s.SaveArtifact(ctx, art(e.ID)); !errors.Is(err, ErrArtifactExists) {
		t.Fatalf("second artifact must be ErrArtifactExists, got %v", err)
	}
}

func TestStagedArtifactsExcludesActive(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.SaveArtifact(ctx, art(e.ID))
	if l, err := s.StagedArtifacts(ctx); err != nil || len(l) != 0 {
		t.Fatalf("running execution must be excluded: %+v %v", l, err)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0); err != nil {
		t.Fatal(err)
	}
	if l, err := s.StagedArtifacts(ctx); err != nil || len(l) != 1 || l[0].StagingPath == "" {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestDestinationsLifecycleAndMultiAccount(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	err := s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "pg/x.zip"}, {"a2", "pg/x.zip"}})
	if err != nil {
		t.Fatal(err)
	}
	dests, _ := s.Destinations(ctx, e.ID)
	if len(dests) != 2 || dests[0].Status != domain.DestPending || dests[0].AccountName != "gdrive-1" || dests[1].AccountName != "gdrive-2" || dests[0].Provider != "gdrive" {
		t.Fatalf("%+v", dests)
	}

	if err := s.MarkDestUploading(ctx, dests[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDestProgress(ctx, dests[0].ID, 500); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDestSucceeded(ctx, dests[0].ID, 1000); err != nil {
		t.Fatal(err)
	}
	retry := time.Now().Add(time.Minute)
	s.MarkDestUploading(ctx, dests[1].ID)
	if err := s.MarkDestFailed(ctx, dests[1].ID, "quota exceeded", &retry); err != nil {
		t.Fatal(err)
	}

	dests, _ = s.Destinations(ctx, e.ID)
	d0, d1 := dests[0], dests[1]
	if d0.Status != domain.DestSucceeded || d0.Attempts != 1 || d0.BytesUploaded != 1000 || d0.FinishedAt == nil {
		t.Fatalf("d0 %+v", d0)
	}
	if d1.Status != domain.DestFailed || d1.Error != "quota exceeded" || d1.NextRetryAt == nil || d1.Attempts != 1 {
		t.Fatalf("d1 %+v", d1)
	}
	// kegagalan final: tanpa next retry
	if err := s.MarkDestUploading(ctx, d1.ID); err != nil {
		t.Fatalf("retryable failure may restart: %v", err)
	}
	s.MarkDestFailed(ctx, d1.ID, "still failing", nil)
	dests, _ = s.Destinations(ctx, e.ID)
	if dests[1].NextRetryAt != nil || dests[1].Attempts != 2 {
		t.Fatalf("final failure: %+v", dests[1])
	}
}

func TestDestinationTransitionGuards(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	p, q := d[0].ID, d[1].ID
	bad := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("%s: want ErrInvalidTransition, got %v", name, err)
		}
	}
	bad("succeed from pending", s.MarkDestSucceeded(ctx, p, 1))
	bad("fail from pending", s.MarkDestFailed(ctx, p, "x", nil))
	bad("progress from pending", s.SetDestProgress(ctx, p, 1))
	bad("delete from pending", s.MarkDestDeleted(ctx, p))

	s.MarkDestUploading(ctx, p)
	if err := s.MarkDestUploading(ctx, p); err != nil { // resume after crash: uploading -> uploading
		t.Fatal(err)
	}
	s.MarkDestSucceeded(ctx, p, 5)
	bad("upload after succeeded", s.MarkDestUploading(ctx, p))
	bad("fail after succeeded", s.MarkDestFailed(ctx, p, "x", nil))
	bad("skip after succeeded", s.MarkDestSkipped(ctx, p, "x"))
	bad("progress after succeeded", s.SetDestProgress(ctx, p, 1))

	s.MarkDestUploading(ctx, q)
	s.MarkDestFailed(ctx, q, "x", nil)
	bad("upload after final failure", s.MarkDestUploading(ctx, q))
	bad("skip after final failure", s.MarkDestSkipped(ctx, q, "x"))

	for name, err := range map[string]error{
		"uploading": s.MarkDestUploading(ctx, "nope"),
		"succeeded": s.MarkDestSucceeded(ctx, "nope", 1),
		"failed":    s.MarkDestFailed(ctx, "nope", "x", nil),
		"skipped":   s.MarkDestSkipped(ctx, "nope", "x"),
		"progress":  s.SetDestProgress(ctx, "nope", 1),
		"deleted":   s.MarkDestDeleted(ctx, "nope"),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: want ErrNotFound, got %v", name, err)
		}
	}
	if err := s.MarkDestSucceeded(ctx, q, -1); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("negative bytes: %v", err)
	}
	if err := s.SetDestProgress(ctx, q, -1); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("negative progress: %v", err)
	}
	if err := s.MarkDestDeleted(ctx, p); err != nil {
		t.Fatal(err)
	}
	bad("double delete", s.MarkDestDeleted(ctx, p))
}

func TestDestinationSkipFromPendingAndRetryableFailure(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	if err := s.MarkDestSkipped(ctx, d[0].ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
	retry := time.Now().Add(time.Hour)
	s.MarkDestUploading(ctx, d[1].ID)
	s.MarkDestFailed(ctx, d[1].ID, "x", &retry)
	if err := s.MarkDestSkipped(ctx, d[1].ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Destinations(ctx, e.ID)
	for _, x := range d {
		if x.Status != domain.DestSkipped || x.NextRetryAt != nil || x.Error != "cancelled" || x.FinishedAt == nil {
			t.Fatalf("%+v", x)
		}
	}
}

func TestDestinationErrorTruncatedUTF8SafeAndVerbatim(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, d[0].ID)
	// Redaction is the caller's job: the store keeps the message verbatim (only bounded).
	long := "token=abc " + strings.Repeat("é", 5000)
	s.MarkDestFailed(ctx, d[0].ID, long, nil)
	d, _ = s.Destinations(ctx, e.ID)
	if len(d[0].Error) > maxErrLen || !utf8.ValidString(d[0].Error) || !strings.HasPrefix(d[0].Error, "token=abc é") {
		t.Fatalf("len=%d valid=%v", len(d[0].Error), utf8.ValidString(d[0].Error))
	}
}

func TestUniqueDestinationPerAccount(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	err := s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a1", "k2"}})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("same account twice must be ErrInvalidInput, got %v", err)
	}
	if d, _ := s.Destinations(ctx, e.ID); len(d) != 0 {
		t.Fatalf("must be atomic: %+v", d)
	}
	if err := s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDestinations(ctx, e.ID, []DestSpec{{"a2", "k"}, {"a1", "k"}}); !errors.Is(err, ErrDestinationExists) {
		t.Fatalf("existing destination: %v", err)
	}
	if d, _ := s.Destinations(ctx, e.ID); len(d) != 1 {
		t.Fatalf("failed batch must roll back: %+v", d)
	}
}

func TestCreateDestinationsValidation(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	for i, specs := range [][]DestSpec{
		{{"", "k"}},
		{{"a1", ""}},
		{{"a1", "k\x00"}},
		{{"nope", "k"}},
	} {
		if err := s.CreateDestinations(ctx, e.ID, specs); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	if err := s.CreateDestinations(ctx, "missing", []DestSpec{{"a1", "k"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown execution: %v", err)
	}
	if err := s.CreateDestinations(ctx, e.ID, nil); err != nil {
		t.Fatalf("empty is a no-op: %v", err)
	}
}

func TestRequeueResetsFailedDestinationsAndRequiresArtifact(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	dests, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, dests[0].ID)
	s.MarkDestSucceeded(ctx, dests[0].ID, 10)
	s.MarkDestUploading(ctx, dests[1].ID)
	s.MarkDestFailed(ctx, dests[1].ID, "boom", nil)
	if err := s.Finish(ctx, e.ID, domain.StatusPartial, "1 failed", 0, 0); err != nil {
		t.Fatal(err)
	}

	if err := s.Requeue(ctx, e.ID); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("want ErrNoArtifact, got %v", err)
	}
	s.SaveArtifact(ctx, art(e.ID))
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusQueued || got.Attempt != 2 || got.FinishedAt != nil || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	dests, _ = s.Destinations(ctx, e.ID)
	if dests[0].Status != domain.DestSucceeded {
		t.Fatalf("succeeded destination must stay succeeded: %+v", dests[0])
	}
	if dests[1].Status != domain.DestPending || dests[1].Attempts != 0 || dests[1].Error != "" {
		t.Fatalf("failed destination must reset: %+v", dests[1])
	}
}

func TestLogsAppendAndPage(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	for _, m := range []string{"one", "two", "three"} {
		if err := s.AddLog(ctx, e.ID, "info", "dumping", m); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := s.Logs(ctx, e.ID, 0, 2)
	if err != nil || len(logs) != 2 || logs[0].Message != "one" || logs[1].Message != "two" {
		t.Fatalf("%+v %v", logs, err)
	}
	more, _ := s.Logs(ctx, e.ID, logs[1].ID, 10)
	if len(more) != 1 || more[0].Message != "three" || more[0].Stage != "dumping" {
		t.Fatalf("%+v", more)
	}
	if all, _ := s.Logs(ctx, e.ID, -5, 10); len(all) != 3 {
		t.Fatalf("negative cursor behaves as 0: %+v", all)
	}
}

func TestLogsValidationBoundsAndVerbatim(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	if err := s.AddLog(ctx, e.ID, "fatal", "", "x"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad level: %v", err)
	}
	if err := s.AddLog(ctx, e.ID, "info", "bogus", "x"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad stage: %v", err)
	}
	if err := s.AddLog(ctx, "missing", "info", "", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown execution: %v", err)
	}
	// Redaction is the caller's job: stored verbatim, only bounded and UTF-8 safe.
	long := "password=hunter2 " + strings.Repeat("日", 3000)
	if err := s.AddLog(ctx, e.ID, "warn", "", long); err != nil {
		t.Fatal(err)
	}
	logs, _ := s.Logs(ctx, e.ID, 0, 10)
	if len(logs) != 1 || len(logs[0].Message) > maxLogLen || !utf8.ValidString(logs[0].Message) || !strings.HasPrefix(logs[0].Message, "password=hunter2 日") {
		t.Fatalf("bad stored message: %+v", logs)
	}
	for i := 0; i < 1100; i++ {
		s.AddLog(ctx, e.ID, "debug", "", "m")
	}
	if l, _ := s.Logs(ctx, e.ID, 0, 1000000); len(l) != 1000 {
		t.Fatalf("limit must be capped, got %d", len(l))
	}
	if l, _ := s.Logs(ctx, e.ID, 0, 0); len(l) != 500 {
		t.Fatalf("default limit, got %d", len(l))
	}
}

func TestSuccessfulObjectsAndMarkDeleted(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		s.SetClock(func() time.Time { return base.Add(time.Duration(i) * 24 * time.Hour) })
		e := runningExec(t, s, "j1")
		s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k" + string(rune('0'+i))}})
		d, _ := s.Destinations(ctx, e.ID)
		s.MarkDestUploading(ctx, d[0].ID)
		if i < 2 {
			s.MarkDestSucceeded(ctx, d[0].ID, 1)
		} else {
			s.MarkDestFailed(ctx, d[0].ID, "x", nil)
		}
		if err := s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	objs, err := s.SuccessfulObjects(ctx, "j1")
	if err != nil || len(objs) != 2 || objs[0].ObjectKey != "k1" || objs[1].ObjectKey != "k0" {
		t.Fatalf("objs = %+v err=%v", objs, err)
	}
	if err := s.MarkDestDeleted(ctx, objs[1].DestID); err != nil {
		t.Fatal(err)
	}
	objs, _ = s.SuccessfulObjects(ctx, "j1")
	if len(objs) != 1 {
		t.Fatalf("deleted object must be excluded: %+v", objs)
	}
}

func TestListArtifacts(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	a := art(e.ID)
	a.SizeBytes = 5
	s.SaveArtifact(ctx, a)
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, d[0].ID)
	s.MarkDestSucceeded(ctx, d[0].ID, 5)
	items, err := s.ListArtifacts(ctx, "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("%+v %v", items, err)
	}
	it := items[0]
	if it.JobName != "Job One" || it.SizeBytes != 5 || it.DestinationsTotal != 2 || it.DestinationsSucceeded != 1 {
		t.Fatalf("%+v", it)
	}
	if other, _ := s.ListArtifacts(ctx, "j2", 10); len(other) != 0 {
		t.Fatalf("job filter: %+v", other)
	}
}

func TestTrackedBytes(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	a := art(e.ID)
	a.SizeBytes = 100
	s.SaveArtifact(ctx, a)
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, d[0].ID)
	s.MarkDestSucceeded(ctx, d[0].ID, 100)
	s.MarkDestUploading(ctx, d[1].ID)
	s.MarkDestSucceeded(ctx, d[1].ID, 100)
	// dihitung per salinan tersimpan: 2 destinasi x 100 byte
	if total, err := s.TrackedBytes(ctx); err != nil || total != 200 {
		t.Fatalf("total = %d err=%v", total, err)
	}
	s.MarkDestDeleted(ctx, d[1].ID)
	if total, _ := s.TrackedBytes(ctx); total != 100 {
		t.Fatalf("deleted copy excluded, total = %d", total)
	}
}

func TestSaveArtifactFileNameBoundaries(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	for _, name := range []string{strings.Repeat("a", 256), ".", ".."} {
		a := art(e.ID)
		a.FileName = name
		if _, err := s.SaveArtifact(ctx, a); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("name %q (len %d) must be rejected, got %v", name, len(name), err)
		}
	}
	a := art(e.ID)
	a.FileName = strings.Repeat("a", 255)
	if _, err := s.SaveArtifact(ctx, a); err != nil {
		t.Fatalf("255-byte name must be accepted: %v", err)
	}
}

// seedBulkArtifacts menyisipkan n eksekusi failed berartifact (staged) milik j1 lewat SQL langsung.
func seedBulkArtifacts(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < ?)
		INSERT INTO backup_executions(id,job_id,trigger_type,status,queued_at) SELECT 'bx'||i,'j1','manual','failed','x' FROM seq`, n); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < ?)
		INSERT INTO backup_artifacts(id,execution_id,file_name,size_bytes,sha256,staging_path,created_at)
		SELECT 'ba'||i,'bx'||i,'f.zip',1,?,'/stage/f.zip',printf('2026-01-01T00:00:00.%06dZ', i) FROM seq`, n, sum64); err != nil {
		t.Fatal(err)
	}
}

func TestListArtifactsLimitCap(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	seedBulkArtifacts(t, db, 201)
	if items, err := s.ListArtifacts(ctx, "", 100000); err != nil || len(items) != 200 {
		t.Fatalf("limit must be capped at 200: got %d err=%v", len(items), err)
	}
	if items, err := s.ListArtifacts(ctx, "", 0); err != nil || len(items) != 50 {
		t.Fatalf("default limit 50: got %d err=%v", len(items), err)
	}
}

func TestStagedArtifactsCap(t *testing.T) {
	s, db := newStore(t)
	seedBulkArtifacts(t, db, maxStagedListed+1)
	l, err := s.StagedArtifacts(context.Background())
	if err != nil || len(l) != maxStagedListed {
		t.Fatalf("staged list must be capped at %d: got %d err=%v", maxStagedListed, len(l), err)
	}
}

func TestClearStagingIfIdleGuardsActiveExecutions(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	if _, err := s.SaveArtifact(ctx, art(e.ID)); err != nil {
		t.Fatal(err)
	}
	// running → tidak boleh dibersihkan
	if ok, err := s.ClearStagingIfIdle(ctx, e.ID); err != nil || ok {
		t.Fatalf("running: ok=%v err=%v", ok, err)
	}
	if got, _ := s.ArtifactFor(ctx, e.ID); !got.Staged {
		t.Fatal("staging of a running execution must be kept")
	}
	if err := s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	// queued (hasil requeue) → tidak boleh dibersihkan
	if ok, err := s.ClearStagingIfIdle(ctx, e.ID); err != nil || ok {
		t.Fatalf("queued: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.CancelQueued(ctx, e.ID); !ok {
		t.Fatal("cancel queued")
	}
	if ok, err := s.ClearStagingIfIdle(ctx, e.ID); err != nil || !ok {
		t.Fatalf("finished: ok=%v err=%v", ok, err)
	}
	if got, _ := s.ArtifactFor(ctx, e.ID); got.Staged {
		t.Fatal("staging must be cleared")
	}
	// sudah bersih / tidak ada → false
	if ok, err := s.ClearStagingIfIdle(ctx, e.ID); err != nil || ok {
		t.Fatalf("second clear: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ClearStagingIfIdle(ctx, "nope"); err != nil || ok {
		t.Fatalf("unknown: ok=%v err=%v", ok, err)
	}
}
