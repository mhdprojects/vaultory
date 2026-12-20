package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrRateLimited        = errors.New("auth: too many failed attempts")
	ErrInvalidInput       = errors.New("auth: invalid input")
	ErrWeakPassword       = errors.New("auth: password not allowed")
)

// DefaultPassword adalah password bawaan (dev); memakainya tidak dianggap "sudah diganti".
const DefaultPassword = "password-dev-123"

const (
	minUsername = 3
	maxUsername = 64
	minPassword = 10
)

type Service struct {
	store     *Store
	limiter   *Limiter
	ttl       time.Duration
	dummyHash string // dipakai agar waktu login user tak dikenal mirip user valid

	// loginMu serializes the check -> verify -> record sequence in Login.
	// Without it, concurrent attempts from one key would all pass Allowed
	// before any Fail is recorded (bypassing the rate limit), and each would
	// allocate Argon2 memory in parallel. Serializing logins is acceptable
	// for a single-admin tool.
	loginMu sync.Mutex

	// setupMu serializes Setup. Setup is unauthenticated, so it checks the
	// setup state before hashing (rejecting cheaply once setup is done) and
	// holds this lock across hash+create so at most one setup Argon2 hash
	// (64 MiB) is in flight at a time.
	setupMu sync.Mutex
}

func NewService(store *Store, limiter *Limiter, ttl time.Duration) *Service {
	dummy, _ := HashPassword("vaultory-dummy-password")
	return &Service{store: store, limiter: limiter, ttl: ttl, dummyHash: dummy}
}

func (s *Service) TTL() time.Duration { return s.ttl }

func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	n, err := s.store.CountUsers(ctx)
	return n == 0, err
}

func (s *Service) Setup(ctx context.Context, username, password string) (User, string, error) {
	username = strings.TrimSpace(username)
	if l := len(username); l < minUsername || l > maxUsername {
		return User{}, "", ErrInvalidInput
	}
	if len(password) < minPassword {
		return User{}, "", ErrInvalidInput
	}

	s.setupMu.Lock()
	defer s.setupMu.Unlock()

	// Cheap pre-check before the expensive hash; CreateFirstUser remains the
	// authoritative atomic guard.
	need, err := s.NeedsSetup(ctx)
	if err != nil {
		return User{}, "", err
	}
	if !need {
		return User{}, "", ErrSetupDone
	}
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, "", err
	}
	u, err := s.store.CreateFirstUser(ctx, username, hash, password != DefaultPassword)
	if err != nil {
		return User{}, "", err
	}
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

func (s *Service) Login(ctx context.Context, ip, username, password string) (User, string, error) {
	u, err := s.checkCredentials(ctx, ip, username, password)
	if err != nil {
		return User{}, "", err
	}
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

// checkCredentials runs the rate-limit check, password verification and
// failure/success recording as one critical section (see loginMu).
func (s *Service) checkCredentials(ctx context.Context, ip, username, password string) (User, error) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()

	if !s.limiter.Allowed(ip) {
		return User{}, ErrRateLimited
	}
	u, hash, err := s.store.UserByUsername(ctx, strings.TrimSpace(username))
	if errors.Is(err, ErrNotFound) {
		VerifyPassword(password, s.dummyHash)
		s.limiter.Fail(ip)
		return User{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, err
	}
	ok, err := VerifyPassword(password, hash)
	if err != nil || !ok {
		s.limiter.Fail(ip)
		return User{}, ErrInvalidCredentials
	}
	s.limiter.Reset(ip)
	return u, nil
}

// ChangePassword mengganti password user setelah memverifikasi password lama.
// Memakai limiter login yang sama agar password lama tak bisa ditebak lewat endpoint ini.
// Sesi lain milik user dicabut; sesi dengan keepToken dipertahankan.
func (s *Service) ChangePassword(ctx context.Context, ip string, u User, keepToken, current, next string) error {
	if len(next) < minPassword {
		return ErrInvalidInput
	}
	if next == DefaultPassword || next == current {
		return ErrWeakPassword
	}
	if _, err := s.checkCredentials(ctx, ip, u.Username, current); err != nil {
		return err
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	return s.store.UpdatePassword(ctx, u.ID, hash, keepToken)
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, token)
}

func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	return s.store.UserBySession(ctx, token)
}
