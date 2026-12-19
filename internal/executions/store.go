package executions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

// maxErrLen membatasi panjang error_message yang disimpan (byte).
const maxErrLen = 2000

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

func ts(t time.Time) string { return domain.FormatTime(t) }

func parseNullTime(n sql.NullString) *time.Time {
	if !n.Valid {
		return nil
	}
	t, err := domain.ParseTime(n.String)
	if err != nil {
		return nil
	}
	return &t
}

// maxLogLen membatasi panjang satu pesan log (byte).
const maxLogLen = 4096

// truncateMsg memotong pesan error di batas rune agar tetap UTF-8 valid.
func truncateMsg(m string) string { return truncateTo(m, maxErrLen) }

// truncateTo memotong m menjadi paling banyak max byte tanpa memecah rune.
func truncateTo(m string, max int) string {
	if len(m) <= max {
		return m
	}
	for max > 0 && !utf8.RuneStart(m[max]) {
		max--
	}
	return m[:max]
}

// withWriteTx menjalankan fn dalam transaksi BEGIN IMMEDIATE (penulis diserialisasi sejak awal).
func (s *Store) withWriteTx(ctx context.Context, fn func(c *sql.Conn) error) error {
	c, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = c.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(c); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

const execCols = `e.id, e.job_id, e.trigger_type, e.status, e.stage, e.attempt, e.queued_at, e.started_at, e.finished_at,
	e.error_message, e.files_count, e.bytes_processed`

func scanExec(row interface{ Scan(...any) error }, withName, withDownload bool) (Execution, error) {
	var e Execution
	var trig, status, stage, queued string
	var started, finished sql.NullString
	dest := []any{&e.ID, &e.JobID, &trig, &status, &stage, &e.Attempt, &queued, &started, &finished, &e.Error, &e.FilesCount, &e.BytesProcessed}
	var download sql.NullString
	if withName {
		dest = append(dest, &e.JobName)
	}
	if withDownload { // hanya baris List
		dest = append(dest, &download)
	}
	if err := row.Scan(dest...); err != nil {
		return Execution{}, err
	}
	e.Trigger, e.Status, e.Stage = domain.Trigger(trig), domain.Status(status), domain.Stage(stage)
	e.QueuedAt, _ = domain.ParseTime(queued)
	e.StartedAt, e.FinishedAt = parseNullTime(started), parseNullTime(finished)
	e.DownloadDestID = download.String
	return e, nil
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getExec(ctx context.Context, q queryer, id string) (Execution, error) {
	e, err := scanExec(q.QueryRowContext(ctx,
		`SELECT `+execCols+`, j.name FROM backup_executions e JOIN backup_jobs j ON j.id = e.job_id WHERE e.id = ?`, id), true, false)
	if errors.Is(err, sql.ErrNoRows) {
		return Execution{}, ErrNotFound
	}
	return e, err
}

func currentStatus(ctx context.Context, q queryer, id string) (domain.Status, error) {
	var cur string
	if err := q.QueryRowContext(ctx, `SELECT status FROM backup_executions WHERE id = ?`, id).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return domain.Status(cur), nil
}

// Enqueue membuat eksekusi berstatus queued. Bila allowOverlap=false dan job sudah punya eksekusi queued/running,
// mengembalikan ErrOverlap. Pemeriksaan dan INSERT berada dalam satu transaksi BEGIN IMMEDIATE.
func (s *Store) Enqueue(ctx context.Context, jobID string, trigger domain.Trigger, allowOverlap bool) (Execution, error) {
	if !trigger.Valid() {
		return Execution{}, fmt.Errorf("%w: trigger", ErrInvalidInput)
	}
	id := uuid.NewString()
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		var exists int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM backup_jobs WHERE id = ?`, jobID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrJobNotFound
		}
		if !allowOverlap {
			var active int
			if err := c.QueryRowContext(ctx,
				`SELECT count(*) FROM backup_executions WHERE job_id = ? AND status IN ('queued','running')`, jobID).Scan(&active); err != nil {
				return err
			}
			if active > 0 {
				return ErrOverlap
			}
		}
		_, err := c.ExecContext(ctx,
			`INSERT INTO backup_executions(id, job_id, trigger_type, status, stage, attempt, queued_at)
			 VALUES (?, ?, ?, 'queued', '', 1, ?)`, id, jobID, string(trigger), ts(s.now()))
		return err
	})
	if err != nil {
		return Execution{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Execution, error) {
	return getExec(ctx, s.db, id)
}

// Claim mengambil eksekusi queued tertua (FIFO: queued_at lalu rowid) dan menandainya running.
// Seleksi dan UPDATE (dengan guard status='queued') berada dalam satu transaksi BEGIN IMMEDIATE sehingga
// tepat satu pemanggil menang per baris. Mengembalikan nil bila antrean kosong.
func (s *Store) Claim(ctx context.Context) (*Execution, error) {
	var out *Execution
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		var id string
		err := c.QueryRowContext(ctx,
			`SELECT id FROM backup_executions WHERE status = 'queued' ORDER BY queued_at, rowid LIMIT 1`).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !domain.CanTransition(domain.StatusQueued, domain.StatusRunning) {
			return ErrInvalidTransition
		}
		res, err := c.ExecContext(ctx,
			`UPDATE backup_executions
			 SET status = 'running', stage = '', started_at = COALESCE(started_at, ?), finished_at = NULL
			 WHERE id = ? AND status = 'queued'`, ts(s.now()), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInvalidTransition
		}
		e, err := getExec(ctx, c, id)
		if err != nil {
			return err
		}
		out = &e
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SetStage memperbarui stage eksekusi yang sedang running.
func (s *Store) SetStage(ctx context.Context, id string, stage domain.Stage) error {
	switch stage {
	case domain.StageNone, domain.StageDumping, domain.StageArchiving, domain.StageValidating, domain.StageUploading:
	default:
		return fmt.Errorf("%w: stage", ErrInvalidInput)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE backup_executions SET stage = ? WHERE id = ? AND status = 'running'`, string(stage), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, err := currentStatus(ctx, s.db, id); err != nil {
		return err
	}
	return ErrInvalidTransition
}

// Finish memindahkan eksekusi ke status akhir (bukan queued/running) sesuai state machine dan mengosongkan stage.
// UPDATE memakai guard status saat ini (compare-and-swap).
func (s *Store) Finish(ctx context.Context, id string, to domain.Status, errMsg string, files, bytes int64) error {
	if !to.Terminal() {
		return ErrInvalidTransition
	}
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		cur, err := currentStatus(ctx, c, id)
		if err != nil {
			return err
		}
		if !domain.CanTransition(cur, to) {
			return ErrInvalidTransition
		}
		res, err := c.ExecContext(ctx,
			`UPDATE backup_executions SET status=?, stage='', finished_at=?, error_message=?, files_count=?, bytes_processed=?
			 WHERE id=? AND status=?`,
			string(to), ts(s.now()), truncateMsg(errMsg), files, bytes, id, string(cur))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// CancelQueued membatalkan eksekusi yang belum diklaim. false bila status bukan queued (mis. sudah running);
// pembatalan eksekusi running ditangani worker pool lewat context. Eksekusi yang tidak ada → false, nil.
func (s *Store) CancelQueued(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		if !domain.CanTransition(domain.StatusQueued, domain.StatusCancelled) {
			return ErrInvalidTransition
		}
		res, err := c.ExecContext(ctx,
			`UPDATE backup_executions SET status='cancelled', stage='', finished_at=?, error_message='cancelled before start'
			 WHERE id = ? AND status = 'queued'`, ts(s.now()), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		ok = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return ok, nil
}

// Requeue (retry upload): partial/failed/interrupted → queued, dengan syarat artifact masih ada di staging.
// Bila job tidak mengizinkan overlap dan ada eksekusi lain (queued/running) dari job yang sama → ErrOverlap.
// Destinasi failed/skipped/uploading dikembalikan ke pending dengan attempts, bytes_uploaded, dan started_at direset. Atomik dengan guard status.
func (s *Store) Requeue(ctx context.Context, id string) error {
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		cur, err := currentStatus(ctx, c, id)
		if err != nil {
			return err
		}
		if !domain.CanTransition(cur, domain.StatusQueued) {
			return ErrInvalidTransition
		}
		var jobID string
		var allowOverlap int
		if err := c.QueryRowContext(ctx,
			`SELECT e.job_id, j.allow_overlap FROM backup_executions e JOIN backup_jobs j ON j.id = e.job_id WHERE e.id = ?`, id).Scan(&jobID, &allowOverlap); err != nil {
			return err
		}
		if allowOverlap == 0 {
			var active int
			if err := c.QueryRowContext(ctx,
				`SELECT count(*) FROM backup_executions WHERE job_id = ? AND id <> ? AND status IN ('queued','running')`, jobID, id).Scan(&active); err != nil {
				return err
			}
			if active > 0 {
				return ErrOverlap
			}
		}
		var staged int
		if err := c.QueryRowContext(ctx,
			`SELECT count(*) FROM backup_artifacts WHERE execution_id = ? AND staging_path IS NOT NULL`, id).Scan(&staged); err != nil {
			return err
		}
		if staged == 0 {
			return ErrNoArtifact
		}
		res, err := c.ExecContext(ctx,
			`UPDATE backup_executions SET status='queued', stage='', queued_at=?, finished_at=NULL, error_message='', attempt=attempt+1
			 WHERE id=? AND status=?`, ts(s.now()), id, string(cur))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInvalidTransition
		}
		_, err = c.ExecContext(ctx,
			`UPDATE execution_destinations SET status='pending', attempts=0, next_retry_at=NULL, error_message='', finished_at=NULL,
			 bytes_uploaded=0, started_at=NULL
			 WHERE execution_id = ? AND status IN ('failed','skipped','uploading')`, id)
		return err
	})
}

// MarkRunningInterrupted dipanggil saat startup: semua eksekusi running menjadi interrupted. Mengembalikan id-nya.
func (s *Store) MarkRunningInterrupted(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		if !domain.CanTransition(domain.StatusRunning, domain.StatusInterrupted) {
			return ErrInvalidTransition
		}
		rows, err := c.QueryContext(ctx,
			`UPDATE backup_executions SET status='interrupted', stage='', finished_at=?, error_message='interrupted by application restart'
			 WHERE status='running' RETURNING id`, ts(s.now()))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return rows.Close()
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *Store) List(ctx context.Context, f Filter) ([]Execution, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if f.Status != "" && !f.Status.Valid() {
		return nil, fmt.Errorf("%w: status", ErrInvalidInput)
	}
	var where []string
	var args []any
	if f.JobID != "" {
		where = append(where, "e.job_id = ?")
		args = append(args, f.JobID)
	}
	if f.Status != "" {
		where = append(where, "e.status = ?")
		args = append(args, string(f.Status))
	}
	if f.BeforeID != "" {
		where = append(where, "(e.queued_at, e.rowid) < (SELECT queued_at, rowid FROM backup_executions WHERE id = ?)")
		args = append(args, f.BeforeID)
	}
	// download_dest_id: destinasi Local pertama yang sukses dan belum dihapus (NULL bila tidak ada); subquery,
	// jadi tidak ada query per baris.
	q := `SELECT ` + execCols + `, j.name, (SELECT d.id FROM execution_destinations d JOIN storage_accounts a ON a.id = d.account_id
		WHERE d.execution_id = e.id AND a.provider = 'local' AND d.status = 'succeeded' AND d.deleted_at IS NULL
		ORDER BY a.name, d.id LIMIT 1) FROM backup_executions e JOIN backup_jobs j ON j.id = e.job_id`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY e.queued_at DESC, e.rowid DESC LIMIT ?"
	args = append(args, limit)
	// Pemeriksaan BeforeID dan query halaman berada dalam satu snapshot baca.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if f.BeforeID != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM backup_executions WHERE id = ?`, f.BeforeID).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("%w: before_id", ErrInvalidInput)
		}
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Execution
	for rows.Next() {
		e, err := scanExec(rows, true, true)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CountByStatus(ctx context.Context) (map[domain.Status]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, count(*) FROM backup_executions GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[domain.Status]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[domain.Status(st)] = n
	}
	return out, rows.Err()
}

// LastBackupTime: waktu selesai terbaru dari eksekusi succeeded/partial. nil bila belum ada.
func (s *Store) LastBackupTime(ctx context.Context) (*time.Time, error) {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT max(finished_at) FROM backup_executions WHERE status IN ('succeeded','partial')`).Scan(&v)
	if err != nil {
		return nil, err
	}
	return parseNullTime(v), nil
}

// LastQueuedAt: kapan eksekusi terakhir sebuah job diantrekan (untuk deteksi jadwal terlewat). nil bila belum pernah.
func (s *Store) LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error) {
	var v sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT max(queued_at) FROM backup_executions WHERE job_id = ?`, jobID).Scan(&v); err != nil {
		return nil, err
	}
	return parseNullTime(v), nil
}

// InterruptedSince mengembalikan id eksekusi interrupted yang selesai pada/setelah since (untuk recovery).
func (s *Store) InterruptedSince(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM backup_executions WHERE status = 'interrupted' AND finished_at >= ? ORDER BY finished_at`, ts(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
