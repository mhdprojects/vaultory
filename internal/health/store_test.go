package health

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

func seedConn(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO database_connections
		(id,name,db_type,host,port,username,password_enc,database_name,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, "conn-"+id, "postgres", "h", 5432, "u", "enc", "d", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
}

func res(status domain.HealthStatus, msg string) domain.HealthResult {
	return domain.HealthResult{Status: status, LatencyMS: 5, ServerVersion: "16.1", ToolVersion: "16.2", Message: msg}
}

func TestSaveReportsStatusChanges(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	s := NewStore(db)
	ctx := context.Background()

	changed, err := s.Save(ctx, "c1", res(domain.Healthy, "OK"))
	if err != nil || !changed {
		t.Fatalf("first save: changed=%v err=%v", changed, err)
	}
	if changed, _ := s.Save(ctx, "c1", res(domain.Healthy, "OK")); changed {
		t.Fatal("same status must not report change")
	}
	if changed, _ := s.Save(ctx, "c1", res(domain.Unhealthy, "down")); !changed {
		t.Fatal("different status must report change")
	}
}

func TestLatestAndHistory(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	s := NewStore(db)
	ctx := context.Background()

	if r, err := s.Latest(ctx, "c1"); err != nil || r != nil {
		t.Fatalf("empty latest: %v %v", r, err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, st := range []domain.HealthStatus{domain.Healthy, domain.Degraded, domain.Unhealthy} {
		s.now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		if _, err := s.Save(ctx, "c1", res(st, string(st))); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := s.Latest(ctx, "c1")
	if err != nil || latest.Status != domain.Unhealthy || latest.Message != "unhealthy" {
		t.Fatalf("latest = %+v err=%v", latest, err)
	}
	hist, err := s.History(ctx, "c1", 2)
	if err != nil || len(hist) != 2 || hist[0].Status != domain.Unhealthy || hist[1].Status != domain.Degraded {
		t.Fatalf("history = %+v err=%v", hist, err)
	}
	if !hist[0].CheckedAt.Equal(base.Add(2 * time.Minute)) {
		t.Fatalf("checked_at = %v", hist[0].CheckedAt)
	}
}

func TestPrune(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	seedConn(t, db, "c2")
	s := NewStore(db)
	ctx := context.Background()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)

	for i := 0; i < 5; i++ { // 5 baris baru pada c1
		s.now = func() time.Time { return now.Add(-time.Duration(i) * time.Minute) }
		s.Save(ctx, "c1", res(domain.Healthy, "ok"))
	}
	s.now = func() time.Time { return now.AddDate(0, 0, -30) } // 1 baris sangat lama pada c2
	s.Save(ctx, "c2", res(domain.Healthy, "old"))

	if err := s.Prune(ctx, now.AddDate(0, 0, -7), 3); err != nil {
		t.Fatal(err)
	}
	h1, _ := s.History(ctx, "c1", 100)
	h2, _ := s.History(ctx, "c2", 100)
	if len(h1) != 3 {
		t.Fatalf("c1 should keep newest 3, got %d", len(h1))
	}
	if len(h2) != 0 {
		t.Fatalf("c2 old row should be pruned, got %d", len(h2))
	}
}
