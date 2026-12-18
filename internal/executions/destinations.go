package executions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

// CreateDestinations membuat baris destinasi pending untuk eksekusi, atomik (semua atau tidak sama sekali).
// Spec kosong adalah no-op. Akun ganda dalam satu batch, field kosong, atau akun tak dikenal -> ErrInvalidInput;
// eksekusi tak ada -> ErrNotFound; akun sudah punya destinasi pada eksekusi ini -> ErrDestinationExists.
func (s *Store) CreateDestinations(ctx context.Context, executionID string, specs []DestSpec) error {
	if len(specs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, sp := range specs {
		if sp.AccountID == "" || sp.ObjectKey == "" || strings.ContainsRune(sp.ObjectKey, 0) {
			return fmt.Errorf("%w: destination", ErrInvalidInput)
		}
		if seen[sp.AccountID] {
			return fmt.Errorf("%w: duplicate account %s", ErrInvalidInput, sp.AccountID)
		}
		seen[sp.AccountID] = true
	}
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		if _, err := currentStatus(ctx, c, executionID); err != nil {
			return err
		}
		for _, sp := range specs {
			var n int
			if err := c.QueryRowContext(ctx, `SELECT count(*) FROM storage_accounts WHERE id = ?`, sp.AccountID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("%w: unknown account", ErrInvalidInput)
			}
			if err := c.QueryRowContext(ctx,
				`SELECT count(*) FROM execution_destinations WHERE execution_id = ? AND account_id = ?`, executionID, sp.AccountID).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return ErrDestinationExists
			}
			if _, err := c.ExecContext(ctx,
				`INSERT INTO execution_destinations(id, execution_id, account_id, object_key, status) VALUES(?,?,?,?, 'pending')`,
				uuid.NewString(), executionID, sp.AccountID, sp.ObjectKey); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) Destinations(ctx context.Context, executionID string) ([]Destination, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.execution_id, d.account_id, a.name, a.provider, d.object_key, d.status, d.attempts, d.next_retry_at,
		        d.bytes_uploaded, d.error_message, d.started_at, d.finished_at, d.deleted_at
		 FROM execution_destinations d JOIN storage_accounts a ON a.id = d.account_id
		 WHERE d.execution_id = ? ORDER BY a.name, d.id`, executionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Destination
	for rows.Next() {
		var d Destination
		var status string
		var next, started, finished, deleted sql.NullString
		if err := rows.Scan(&d.ID, &d.ExecutionID, &d.AccountID, &d.AccountName, &d.Provider, &d.ObjectKey, &status,
			&d.Attempts, &next, &d.BytesUploaded, &d.Error, &started, &finished, &deleted); err != nil {
			return nil, err
		}
		d.Status = domain.DestStatus(status)
		d.NextRetryAt, d.StartedAt, d.FinishedAt, d.DeletedAt = parseNullTime(next), parseNullTime(started), parseNullTime(finished), parseNullTime(deleted)
		out = append(out, d)
	}
	return out, rows.Err()
}

// Guard (kondisi baris saat ini) untuk tiap perubahan status destinasi. Status tujuan selalu valid
// (domain.DestStatus.Valid) karena ditulis literal di UPDATE dan dijaga CHECK di skema.
//
// Transisi legal:
//
//	pending|uploading|failed(retryable)  -> uploading   (percobaan baru; uploading->uploading = lanjut setelah crash)
//	uploading                            -> succeeded | failed
//	pending|uploading|failed(retryable)  -> skipped     (dibatalkan; failed final tidak bisa di-skip)
//	succeeded                            -> deleted_at diisi (sekali)
//
// failed final (next_retry_at NULL) hanya bisa dihidupkan lagi oleh Requeue.
const (
	guardStart  = `status IN ('pending','uploading') OR (status = 'failed' AND next_retry_at IS NOT NULL)`
	guardFinish = `status = 'uploading'`
	guardSkip   = guardStart
	guardDelete = `status = 'succeeded' AND deleted_at IS NULL`
)

// updateDest menjalankan UPDATE ber-guard (compare-and-swap) dalam transaksi BEGIN IMMEDIATE.
// 0 baris terpengaruh: destinasi tidak ada -> ErrNotFound, selain itu ErrInvalidTransition.
func (s *Store) updateDest(ctx context.Context, id, set, guard string, setArgs ...any) error {
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		args := append(append([]any{}, setArgs...), id)
		res, err := c.ExecContext(ctx, `UPDATE execution_destinations SET `+set+` WHERE id = ? AND (`+guard+`)`, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return nil
		}
		var one int
		if err := c.QueryRowContext(ctx, `SELECT 1 FROM execution_destinations WHERE id = ?`, id).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return ErrInvalidTransition
	})
}

// MarkDestUploading memulai percobaan baru: attempts+1, status uploading.
func (s *Store) MarkDestUploading(ctx context.Context, id string) error {
	return s.updateDest(ctx, id,
		`status='uploading', attempts=attempts+1, next_retry_at=NULL, error_message='', bytes_uploaded=0, started_at=?, finished_at=NULL`,
		guardStart, ts(s.now()))
}

// SetDestProgress memperbarui byte terunggah; hanya saat status uploading.
func (s *Store) SetDestProgress(ctx context.Context, id string, bytes int64) error {
	if bytes < 0 {
		return fmt.Errorf("%w: bytes", ErrInvalidInput)
	}
	return s.updateDest(ctx, id, `bytes_uploaded=?`, guardFinish, bytes)
}

func (s *Store) MarkDestSucceeded(ctx context.Context, id string, bytes int64) error {
	if bytes < 0 {
		return fmt.Errorf("%w: bytes", ErrInvalidInput)
	}
	return s.updateDest(ctx, id,
		`status='succeeded', bytes_uploaded=?, error_message='', next_retry_at=NULL, finished_at=?`,
		guardFinish, bytes, ts(s.now()))
}

// MarkDestFailed: nextRetry != nil berarti percobaan ulang dijadwalkan; nil berarti gagal final.
// errMsg dipotong (UTF-8 aman) tetapi tidak diredaksi: pemanggil wajib menghapus rahasia lebih dulu.
func (s *Store) MarkDestFailed(ctx context.Context, id, errMsg string, nextRetry *time.Time) error {
	var next any
	if nextRetry != nil {
		next = ts(*nextRetry)
	}
	return s.updateDest(ctx, id,
		`status='failed', error_message=?, next_retry_at=?, finished_at=?`,
		guardFinish, truncateMsg(errMsg), next, ts(s.now()))
}

// MarkDestSkipped menandai destinasi dibatalkan (tidak akan diunggah lagi pada percobaan ini).
func (s *Store) MarkDestSkipped(ctx context.Context, id, reason string) error {
	return s.updateDest(ctx, id,
		`status='skipped', error_message=?, next_retry_at=NULL, finished_at=?`,
		guardSkip, truncateMsg(reason), ts(s.now()))
}

// MarkDestDeleted menandai objek sudah dihapus oleh retention (hanya untuk destinasi succeeded, sekali).
func (s *Store) MarkDestDeleted(ctx context.Context, id string) error {
	return s.updateDest(ctx, id, `deleted_at=?`, guardDelete, ts(s.now()))
}

// SuccessfulObjects mengembalikan objek sukses (belum dihapus) milik sebuah job, terbaru lebih dulu.
func (s *Store) SuccessfulObjects(ctx context.Context, jobID string) ([]ObjectRef, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.execution_id, d.account_id, d.object_key, d.finished_at
		 FROM execution_destinations d JOIN backup_executions e ON e.id = d.execution_id
		 WHERE e.job_id = ? AND d.status = 'succeeded' AND d.deleted_at IS NULL
		 ORDER BY d.finished_at DESC, d.id DESC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ObjectRef
	for rows.Next() {
		var o ObjectRef
		var fin string
		if err := rows.Scan(&o.DestID, &o.ExecutionID, &o.AccountID, &o.ObjectKey, &fin); err != nil {
			return nil, err
		}
		o.Created, _ = domain.ParseTime(fin)
		out = append(out, o)
	}
	return out, rows.Err()
}
