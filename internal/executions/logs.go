package executions

import (
	"context"
	"fmt"

	"vaultory/internal/domain"
)

func validLevel(l string) bool {
	switch l {
	case "debug", "info", "warn", "error":
		return true
	}
	return false
}

func validStage(st domain.Stage) bool {
	switch st {
	case domain.StageNone, domain.StageDumping, domain.StageArchiving, domain.StageValidating, domain.StageUploading:
		return true
	}
	return false
}

// AddLog menambahkan satu baris log. level harus debug|info|warn|error dan stage salah satu stage dikenal (atau kosong).
// Pesan dipotong ke maxLogLen byte (UTF-8 aman) dan disimpan apa adanya: lapisan ini TIDAK melakukan redaksi rahasia,
// pemanggil wajib meredaksi sebelum memanggil. Eksekusi tidak ada -> ErrNotFound.
func (s *Store) AddLog(ctx context.Context, executionID, level, stage, message string) error {
	if !validLevel(level) {
		return fmt.Errorf("%w: log level", ErrInvalidInput)
	}
	if !validStage(domain.Stage(stage)) {
		return fmt.Errorf("%w: log stage", ErrInvalidInput)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO backup_logs(execution_id, ts, level, stage, message)
		 SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM backup_executions WHERE id = ?)`,
		executionID, ts(s.now()), level, stage, truncateTo(message, maxLogLen), executionID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Logs mengembalikan log dengan id > afterID, urut naik berdasarkan id (keyset, untuk paging dan tailing).
// afterID < 0 dianggap 0; limit <=0 -> 500, maks 1000.
// Eksekusi yang tidak dikenal menghasilkan daftar kosong (bukan ErrNotFound); pemanggil memeriksa keberadaan lebih dulu.
func (s *Store) Logs(ctx context.Context, executionID string, afterID int64, limit int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 1000 {
		limit = 1000
	}
	if afterID < 0 {
		afterID = 0
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ts, level, stage, message FROM backup_logs WHERE execution_id = ? AND id > ? ORDER BY id LIMIT ?`,
		executionID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var l LogEntry
		var t string
		if err := rows.Scan(&l.ID, &t, &l.Level, &l.Stage, &l.Message); err != nil {
			return nil, err
		}
		l.Time, _ = domain.ParseTime(t)
		out = append(out, l)
	}
	return out, rows.Err()
}
