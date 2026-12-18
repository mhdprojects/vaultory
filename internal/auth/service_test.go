package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
)

func newService(t *testing.T) *Service {
	t.Helper()
	return NewService(NewStore(dbtest.New(t)), NewLimiter(3, time.Minute), time.Hour)
}

func TestSetupThenLogin(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()

	need, err := svc.NeedsSetup(ctx)
	if err != nil || !need {
		t.Fatalf("needs setup: %v %v", need, err)
	}
	u, tok, err := svc.Setup(ctx, "admin", "a-long-password")
	if err != nil || tok == "" || u.Username != "admin" {
		t.Fatalf("setup: %+v %v", u, err)
	}
	if need, _ := svc.NeedsSetup(ctx); need {
		t.Fatal("setup must be done")
	}
	if _, _, err := svc.Setup(ctx, "x-admin", "another-long-pass"); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second setup: %v", err)
	}
	_, tok2, err := svc.Login(ctx, "1.1.1.1", "admin", "a-long-password")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	got, err := svc.Authenticate(ctx, tok2)
	if err != nil || got.Username != "admin" {
		t.Fatalf("authenticate: %+v %v", got, err)
	}
	svc.Logout(ctx, tok2)
	if _, err := svc.Authenticate(ctx, tok2); err == nil {
		t.Fatal("token must be invalid after logout")
	}
}

func TestSetupValidation(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	if _, _, err := svc.Setup(ctx, "ab", "a-long-password"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("short username: %v", err)
	}
	if _, _, err := svc.Setup(ctx, "admin", "short"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("short password: %v", err)
	}
}

// After setup is complete, Setup must reject with ErrSetupDone without
// running an Argon2 hash (unauthenticated callers must not be able to force
// 64 MiB allocations). 20 rejected calls must take less than ~2 hashes.
func TestSetupDoneSkipsHashing(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	if _, _, err := svc.Setup(ctx, "admin", "a-long-password"); err != nil {
		t.Fatalf("setup: %v", err)
	}

	start := time.Now()
	if _, err := HashPassword("baseline-password"); err != nil {
		t.Fatalf("baseline hash: %v", err)
	}
	oneHash := time.Since(start)

	const n = 20
	start = time.Now()
	for i := 0; i < n; i++ {
		if _, _, err := svc.Setup(ctx, "intruder", "another-long-pass"); !errors.Is(err, ErrSetupDone) {
			t.Fatalf("setup after done: %v", err)
		}
	}
	elapsed := time.Since(start)
	if elapsed >= 2*oneHash {
		t.Fatalf("%d rejected setups took %v, one hash takes %v: setup is hashing before checking state", n, elapsed, oneHash)
	}
}

func TestSetupConcurrentOnlyOneSucceeds(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()

	const n = 10
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := svc.Setup(ctx, "admin", "a-long-password")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	var ok, done int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrSetupDone):
			done++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || done != n-1 {
		t.Fatalf("got %d successes and %d ErrSetupDone, want 1 and %d", ok, done, n-1)
	}
	if c, err := svc.store.CountUsers(ctx); err != nil || c != 1 {
		t.Fatalf("users: %d %v, want 1", c, err)
	}
}

func TestLoginRateLimitHoldsUnderConcurrency(t *testing.T) {
	svc := newService(t) // limiter max=3
	ctx := context.Background()
	svc.Setup(ctx, "admin", "a-long-password")

	const n = 12
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := svc.Login(ctx, "7.7.7.7", "admin", "wrong-password")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	var limited, invalid int
	for err := range errs {
		switch {
		case errors.Is(err, ErrRateLimited):
			limited++
		case errors.Is(err, ErrInvalidCredentials):
			invalid++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if invalid > 3 || limited < n-3 {
		t.Fatalf("rate limit bypassed: %d verified (want <= 3), %d rate-limited (want >= %d)", invalid, limited, n-3)
	}
}

func TestLoginFailuresAndRateLimit(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	svc.Setup(ctx, "admin", "a-long-password")

	if _, _, err := svc.Login(ctx, "9.9.9.9", "admin", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "9.9.9.9", "ghost", "whatever-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user must look the same: %v", err)
	}
	svc.Login(ctx, "9.9.9.9", "admin", "wrong-password")
	if _, _, err := svc.Login(ctx, "9.9.9.9", "admin", "a-long-password"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limit even with correct password, got %v", err)
	}
	if _, _, err := svc.Login(ctx, "8.8.8.8", "admin", "a-long-password"); err != nil {
		t.Fatalf("different IP must still work: %v", err)
	}
}
