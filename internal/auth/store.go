package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

var (
	ErrNotFound  = errors.New("auth: not found")
	ErrSetupDone = errors.New("auth: setup already completed")
)

type User struct {
	ID                 string `json:"id"`
	Username           string `json:"username"`
	MustChangePassword bool   `json:"must_change_password"`
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// CreateFirstUser membuat user hanya bila tabel users masih kosong (atomik).
// changed=false menandai password masih default sehingga user wajib menggantinya.
func (s *Store) CreateFirstUser(ctx context.Context, username, passwordHash string, changed bool) (User, error) {
	id := uuid.NewString()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users(id, username, password_hash, password_changed, created_at)
		 SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`,
		id, username, passwordHash, changed, domain.FormatTime(s.now()))
	if err != nil {
		return User{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return User{}, ErrSetupDone
	}
	return User{ID: id, Username: username, MustChangePassword: !changed}, nil
}

func (s *Store) UserByUsername(ctx context.Context, username string) (User, string, error) {
	var u User
	var hash string
	var changed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, password_changed FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &hash, &changed)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, "", ErrNotFound
	}
	u.MustChangePassword = !changed
	return u, hash, err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateSession mengembalikan token mentah (untuk cookie); yang disimpan hanya hash-nya.
func (s *Store) CreateSession(ctx context.Context, userID string, ttl time.Duration) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, token_hash, expires_at, created_at) VALUES(?,?,?,?,?)`,
		uuid.NewString(), userID, hashToken(token), domain.FormatTime(now.Add(ttl)), domain.FormatTime(now))
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) UserBySession(ctx context.Context, token string) (User, error) {
	var u User
	var changed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.password_changed FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ?`,
		hashToken(token), domain.FormatTime(s.now())).Scan(&u.ID, &u.Username, &changed)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	u.MustChangePassword = !changed
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

// UpdatePassword menyimpan hash baru, menandai password sudah diganti, dan mencabut
// semua sesi user kecuali keepToken (sesi yang sedang dipakai). Satu transaksi.
func (s *Store) UpdatePassword(ctx context.Context, userID, newHash, keepToken string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, password_changed = 1 WHERE id = ?`, newHash, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, userID, hashToken(keepToken)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PurgeExpired(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, domain.FormatTime(s.now()))
	return err
}
