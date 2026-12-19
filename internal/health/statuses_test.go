package health

import (
	"context"
	"testing"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

type staticSource []Monitored

func (f staticSource) ListMonitored(context.Context) ([]Monitored, error) { return f, nil }

func TestStatusSourceReturnsLatestPerMonitoredConnection(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	seedConn(t, db, "c2")
	s := NewStore(db)
	ctx := context.Background()
	if _, err := s.Save(ctx, "c1", res(domain.Unhealthy, "down")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "c1", res(domain.Healthy, "ok")); err != nil {
		t.Fatal(err)
	}
	src := StatusSource{Store: s, Conns: staticSource{{ID: "c1"}, {ID: "c2"}}}
	got, err := src.Statuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != domain.Healthy || got[1] != "" {
		t.Fatalf("statuses = %v", got)
	}
}
