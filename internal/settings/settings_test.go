package settings

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"vaultory/internal/database/dbtest"
)

func TestGetSetDefault(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	if got, _ := s.Get(ctx, KeyMissedRunPolicy, PolicyRunOnce); got != PolicyRunOnce {
		t.Fatalf("default = %q", got)
	}
	if err := s.Set(ctx, KeyMissedRunPolicy, PolicySkip); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, KeyMissedRunPolicy, PolicyRunOnce); got != PolicySkip {
		t.Fatalf("after set = %q", got)
	}
	if err := s.Set(ctx, KeyMissedRunPolicy, PolicyRunOnce); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, KeyMissedRunPolicy, PolicySkip); got != PolicyRunOnce {
		t.Fatalf("overwrite = %q", got)
	}
}

func TestConstants(t *testing.T) {
	if PolicyRunOnce != "run_once" || PolicySkip != "skip" {
		t.Fatal("policy constants changed")
	}
}

func TestSetUnknownKey(t *testing.T) {
	s := New(dbtest.New(t))
	err := s.Set(context.Background(), "nope", "x")
	if !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("err = %v, want ErrUnknownKey", err)
	}
}

func TestGetUnknownKeyReturnsDefault(t *testing.T) {
	s := New(dbtest.New(t))
	got, err := s.Get(context.Background(), "nope", "def")
	if err != nil || got != "def" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSetInvalidValue(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	cases := []struct{ key, val string }{
		{KeyMissedRunPolicy, "bogus"},
		{KeyMissedRunPolicy, ""},
		{KeyMissedRunPolicy, "RUN_ONCE"},
		{KeyTimezone, "Mars/Base"},
		{KeyTimezone, ""},
	}
	for _, c := range cases {
		if err := s.Set(ctx, c.key, c.val); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("Set(%s,%q) err = %v, want ErrInvalidValue", c.key, c.val, err)
		}
	}
	// Nothing must have been stored.
	if got, _ := s.Get(ctx, KeyMissedRunPolicy, "unset"); got != "unset" {
		t.Fatalf("invalid value was stored: %q", got)
	}
}

func TestTypedGettersDefaults(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	p, err := s.MissedRunPolicy(ctx)
	if err != nil || p != PolicyRunOnce {
		t.Fatalf("policy = %q, %v", p, err)
	}
	tz, err := s.Timezone(ctx)
	if err != nil || tz != "UTC" {
		t.Fatalf("tz = %q, %v", tz, err)
	}
}

func TestTypedGettersAfterSet(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	if err := s.Set(ctx, KeyMissedRunPolicy, PolicySkip); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, KeyTimezone, "Asia/Jakarta"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.MissedRunPolicy(ctx); p != PolicySkip {
		t.Fatalf("policy = %q", p)
	}
	if tz, _ := s.Timezone(ctx); tz != "Asia/Jakarta" {
		t.Fatalf("tz = %q", tz)
	}
}

func TestIdempotentUpsert(t *testing.T) {
	db := dbtest.New(t)
	s := New(db)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := s.Set(ctx, KeyTimezone, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, KeyTimezone).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
}

func TestConcurrentSet(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := PolicyRunOnce
			if i%2 == 0 {
				v = PolicySkip
			}
			errs <- s.Set(ctx, KeyMissedRunPolicy, v)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.MissedRunPolicy(ctx)
	if err != nil || (p != PolicyRunOnce && p != PolicySkip) {
		t.Fatalf("policy = %q, %v", p, err)
	}
}

func TestTimezoneTzdata(t *testing.T) {
	s := New(dbtest.New(t))
	if err := s.Set(context.Background(), KeyTimezone, "Asia/Jakarta"); err != nil {
		t.Fatal(fmt.Errorf("Asia/Jakarta must load: %w", err))
	}
}

func TestStagingRetentionDays(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	if got, err := s.StagingRetentionDays(ctx, 7); err != nil || got != 7 {
		t.Fatalf("unset must fall back to default: %d %v", got, err)
	}
	if err := s.SetStagingRetentionDays(ctx, 30); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.StagingRetentionDays(ctx, 7); got != 30 {
		t.Fatalf("after set = %d", got)
	}
	for _, bad := range []int{0, -1, MaxStagingRetentionDays + 1} {
		if err := s.SetStagingRetentionDays(ctx, bad); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("Set(%d) err = %v, want ErrInvalidValue", bad, err)
		}
	}
	if got, _ := s.StagingRetentionDays(ctx, 7); got != 30 {
		t.Fatalf("invalid value changed stored value: %d", got)
	}
	// nilai korup di DB tidak boleh membuat retensi jadi 0: pakai default + error
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value='abc' WHERE key=?`, KeyStagingRetentionDays); err != nil {
		t.Fatal(err)
	}
	if got, err := s.StagingRetentionDays(ctx, 7); err == nil || got != 7 {
		t.Fatalf("corrupt value: got %d err %v, want default 7 + error", got, err)
	}
}
