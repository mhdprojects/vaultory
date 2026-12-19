package health

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

type Record struct {
	ID           string `json:"id"`
	ConnectionID string `json:"connection_id"`
	domain.HealthResult
	CheckedAt time.Time `json:"checked_at"`
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

// Save menyimpan hasil dan melaporkan apakah status berbeda dari hasil sebelumnya (atau ini yang pertama).
func (s *Store) Save(ctx context.Context, connectionID string, r domain.HealthResult) (bool, error) {
	prev, err := s.Latest(ctx, connectionID)
	if err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO health_checks(id, connection_id, status, latency_ms, server_version, tool_version, message, checked_at)
		 VALUES(?,?,?,?,?,?,?,?)`,
		uuid.NewString(), connectionID, string(r.Status), r.LatencyMS, r.ServerVersion, r.ToolVersion, r.Message,
		domain.FormatTime(s.now()))
	if err != nil {
		return false, err
	}
	return prev == nil || prev.Status != r.Status, nil
}

const selectCols = `id, connection_id, status, latency_ms, server_version, tool_version, message, checked_at`

func scan(row interface{ Scan(...any) error }) (Record, error) {
	var rec Record
	var status, checked string
	if err := row.Scan(&rec.ID, &rec.ConnectionID, &status, &rec.LatencyMS, &rec.ServerVersion,
		&rec.ToolVersion, &rec.Message, &checked); err != nil {
		return Record{}, err
	}
	rec.Status = domain.HealthStatus(status)
	t, err := domain.ParseTime(checked)
	if err != nil {
		return Record{}, err
	}
	rec.CheckedAt = t
	return rec, nil
}

// Latest mengembalikan nil bila belum ada riwayat.
func (s *Store) Latest(ctx context.Context, connectionID string) (*Record, error) {
	rec, err := scan(s.db.QueryRowContext(ctx,
		`SELECT `+selectCols+` FROM health_checks WHERE connection_id = ?
		 ORDER BY checked_at DESC, rowid DESC LIMIT 1`, connectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// History mengembalikan hasil terbaru lebih dulu.
func (s *Store) History(ctx context.Context, connectionID string, limit int) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+selectCols+` FROM health_checks WHERE connection_id = ?
		 ORDER BY checked_at DESC, rowid DESC LIMIT ?`, connectionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		rec, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// Prune menghapus baris lebih tua dari olderThan, lalu menyisakan maxPerConnection terbaru per koneksi.
func (s *Store) Prune(ctx context.Context, olderThan time.Time, maxPerConnection int) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM health_checks WHERE checked_at < ?`, domain.FormatTime(olderThan)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM health_checks WHERE rowid IN (
			SELECT rowid FROM (
				SELECT rowid, ROW_NUMBER() OVER (PARTITION BY connection_id ORDER BY checked_at DESC, rowid DESC) AS rn
				FROM health_checks)
			WHERE rn > ?)`, maxPerConnection)
	return err
}
