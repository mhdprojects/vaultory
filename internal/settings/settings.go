// Package settings menyimpan pengaturan aplikasi sederhana (key/value) di SQLite.
package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
	_ "time/tzdata" // embed IANA database so LoadLocation works on Windows
)

const (
	KeyMissedRunPolicy = "missed_run_policy" // PolicyRunOnce (default) | PolicySkip
	KeyTimezone        = "default_timezone"  // IANA name, default "UTC"

	// KeyStagingRetentionDays: lama (hari) artifact staging lokal disimpan sebelum dihapus. Bila belum diset,
	// dipakai default dari config (worker.staging_retention_days).
	KeyStagingRetentionDays = "staging_retention_days"
)

// Batas retensi staging (hari), dipakai juga oleh validasi config dan UI.
const (
	MinStagingRetentionDays = 1
	MaxStagingRetentionDays = 36500
)

const (
	PolicyRunOnce = "run_once"
	PolicySkip    = "skip"
)

const defaultTimezone = "UTC"

var (
	ErrUnknownKey   = errors.New("settings: unknown key")
	ErrInvalidValue = errors.New("settings: invalid value")
)

type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

func validate(key, value string) error {
	switch key {
	case KeyMissedRunPolicy:
		if value != PolicyRunOnce && value != PolicySkip {
			return fmt.Errorf("%w: %s must be %q or %q, got %q", ErrInvalidValue, key, PolicyRunOnce, PolicySkip, value)
		}
	case KeyTimezone:
		if value == "" {
			return fmt.Errorf("%w: %s must not be empty", ErrInvalidValue, key)
		}
		if _, err := time.LoadLocation(value); err != nil {
			return fmt.Errorf("%w: %s: unknown timezone %q", ErrInvalidValue, key, value)
		}
	case KeyStagingRetentionDays:
		n, err := strconv.Atoi(value)
		if err != nil || n < MinStagingRetentionDays || n > MaxStagingRetentionDays {
			return fmt.Errorf("%w: %s must be a whole number between %d and %d", ErrInvalidValue, key,
				MinStagingRetentionDays, MaxStagingRetentionDays)
		}
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	return nil
}

// Get returns the stored value, or def if the key is unset (or unknown).
func (s *Store) Get(ctx context.Context, key, def string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	return v, err
}

// Set validates and upserts a known setting.
func (s *Store) Set(ctx context.Context, key, value string) error {
	if err := validate(key, value); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// MissedRunPolicy returns the catch-up policy (default PolicyRunOnce).
func (s *Store) MissedRunPolicy(ctx context.Context) (string, error) {
	return s.Get(ctx, KeyMissedRunPolicy, PolicyRunOnce)
}

// Timezone returns the default IANA timezone (default "UTC").
func (s *Store) Timezone(ctx context.Context) (string, error) {
	return s.Get(ctx, KeyTimezone, defaultTimezone)
}

// StagingRetentionDays mengembalikan retensi staging (hari); def bila belum diset. Nilai tersimpan yang tidak valid
// (korup) mengembalikan def beserta error, agar pemanggil tidak pernah memakai retensi 0.
func (s *Store) StagingRetentionDays(ctx context.Context, def int) (int, error) {
	v, err := s.Get(ctx, KeyStagingRetentionDays, "")
	if err != nil {
		return def, err
	}
	if v == "" {
		return def, nil
	}
	if err := validate(KeyStagingRetentionDays, v); err != nil {
		return def, err
	}
	n, _ := strconv.Atoi(v)
	return n, nil
}

// SetStagingRetentionDays memvalidasi (1..MaxStagingRetentionDays) lalu menyimpan.
func (s *Store) SetStagingRetentionDays(ctx context.Context, days int) error {
	return s.Set(ctx, KeyStagingRetentionDays, strconv.Itoa(days))
}
