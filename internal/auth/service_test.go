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
