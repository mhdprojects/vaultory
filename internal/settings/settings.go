// Package settings menyimpan pengaturan aplikasi sederhana (key/value) di SQLite.
package settings

import (
	"context"
	"database/sql"
	"errors"
)

const (
	KeyMissedRunPolicy = "missed_run_policy" // "run_once" (default) | "skip"
	KeyTimezone        = "default_timezone"
)

type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

func (s *Store) Get(ctx context.Context, key, def string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	return v, err
}

func (s *Store) Set(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
