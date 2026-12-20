package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
)

func TestStoreCreateFirstUserOnly(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, err := s.CreateFirstUser(ctx, "admin", "hash1", true)
	if err != nil || u.Username != "admin" || u.ID == "" {
		t.Fatalf("first user: %+v %v", u, err)
	}
	if _, err := s.CreateFirstUser(ctx, "other", "hash2", true); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second user must fail with ErrSetupDone, got %v", err)
	}
	n, _ := s.CountUsers(ctx)
	if n != 1 {
		t.Fatalf("count = %d", n)
	}
}

func TestStoreUserByUsername(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	s.CreateFirstUser(ctx, "admin", "H", true)
	u, hash, err := s.UserByUsername(ctx, "admin")
	if err != nil || u.Username != "admin" || hash != "H" {
		t.Fatalf("got %+v %q %v", u, hash, err)
	}
	if _, _, err := s.UserByUsername(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestStoreSessionLifecycle(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, _ := s.CreateFirstUser(ctx, "admin", "H", true)

	tok, err := s.CreateSession(ctx, u.ID, time.Hour)
	if err != nil || tok == "" {
		t.Fatalf("create session: %v", err)
	}
	got, err := s.UserBySession(ctx, tok)
	if err != nil || got.ID != u.ID {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	// hanya hash yang disimpan
	var stored string
	s.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored)
	if stored == tok {
		t.Fatal("raw token must not be stored")
	}
	if err := s.DeleteSession(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserBySession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted session must be gone, got %v", err)
	}
}

func TestStoreExpiredSession(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, _ := s.CreateFirstUser(ctx, "admin", "H", true)
	tok, _ := s.CreateSession(ctx, u.ID, time.Hour)
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := s.UserBySession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session must not resolve, got %v", err)
	}
	if err := s.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("expired session not purged: %d", n)
	}
}
