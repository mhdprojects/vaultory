package auth

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrRateLimited        = errors.New("auth: too many failed attempts")
	ErrInvalidInput       = errors.New("auth: invalid input")
)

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
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, "", err
	}
	u, err := s.store.CreateFirstUser(ctx, username, hash)
	if err != nil {
		return User{}, "", err
	}
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

func (s *Service) Login(ctx context.Context, ip, username, password string) (User, string, error) {
	if !s.limiter.Allowed(ip) {
		return User{}, "", ErrRateLimited
	}
	u, hash, err := s.store.UserByUsername(ctx, strings.TrimSpace(username))
	if errors.Is(err, ErrNotFound) {
		VerifyPassword(password, s.dummyHash)
		s.limiter.Fail(ip)
		return User{}, "", ErrInvalidCredentials
	}
	if err != nil {
		return User{}, "", err
	}
	ok, err := VerifyPassword(password, hash)
	if err != nil || !ok {
		s.limiter.Fail(ip)
		return User{}, "", ErrInvalidCredentials
	}
	s.limiter.Reset(ip)
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, token)
}

func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	return s.store.UserBySession(ctx, token)
}
