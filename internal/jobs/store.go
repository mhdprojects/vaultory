package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"vaultory/internal/domain"
)

type Store struct {
	db  *sql.DB
	now func() time.Time
	// OnChange dipanggil setelah create/update/delete berhasil (mis. untuk sinkronisasi scheduler).
	OnChange func()
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

func (s *Store) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}

func sqliteCode(err error) (int, bool) {
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se.Code(), true
	}
	return 0, false
}

func isUnique(err error) bool {
	if err == nil {
		return false
	}
	if c, ok := sqliteCode(err); ok && (c == sqlite3.SQLITE_CONSTRAINT_UNIQUE || c == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
		return true
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isForeignKey(err error) bool {
	if err == nil {
		return false
	}
	if c, ok := sqliteCode(err); ok && c == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
		return true
	}
	return strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// withWriteTx menjalankan fn dalam transaksi BEGIN IMMEDIATE.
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

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const cols = `id, name, description, job_type, connection_id, files_config_json, zip_level, schedule_cron, timezone,
	allow_overlap, retention_keep_last, retention_keep_days, enabled, created_at, updated_at`

func scan(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var typ, files, created, updated string
	var conn, cronExpr sql.NullString
	var keepLast, keepDays sql.NullInt64
	var overlap, enabled int
	if err := row.Scan(&j.ID, &j.Name, &j.Description, &typ, &conn, &files, &j.ZipLevel, &cronExpr, &j.Timezone,
		&overlap, &keepLast, &keepDays, &enabled, &created, &updated); err != nil {
		return Job{}, err
	}
	j.Type = Type(typ)
	j.ConnectionID = conn.String
	if files != "" {
		j.FilesConfig = json.RawMessage(files)
	}
	j.ScheduleCron = cronExpr.String
	j.AllowOverlap = overlap == 1
	j.Enabled = enabled == 1
	if keepLast.Valid {
		v := int(keepLast.Int64)
		j.RetentionKeepLast = &v
	}
	if keepDays.Valid {
		v := int(keepDays.Int64)
		j.RetentionKeepDays = &v
	}
	var err error
	if j.CreatedAt, err = domain.ParseTime(created); err != nil {
		return Job{}, fmt.Errorf("job %s: created_at: %w", j.ID, err)
	}
	if j.UpdatedAt, err = domain.ParseTime(updated); err != nil {
		return Job{}, fmt.Errorf("job %s: updated_at: %w", j.ID, err)
	}
	return j, nil
}

// loadDestinations membaca destinasi untuk jobIDs (semua job bila kosong).
func (s *Store) loadDestinations(ctx context.Context, jobIDs ...string) (map[string][]Destination, error) {
	query := `SELECT job_id, account_id, remote_dir FROM backup_job_destinations`
	var args []any
	if len(jobIDs) > 0 {
		query += ` WHERE job_id IN (?` + strings.Repeat(",?", len(jobIDs)-1) + `)`
		for _, id := range jobIDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY job_id, remote_dir, account_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Destination{}
	for rows.Next() {
		var jid string
		var d Destination
		if err := rows.Scan(&jid, &d.AccountID, &d.RemoteDir); err != nil {
			return nil, err
		}
		out[jid] = append(out[jid], d)
	}
	return out, rows.Err()
}

func writeDestinations(ctx context.Context, c *sql.Conn, id string, dests []Destination) error {
	for _, d := range dests {
		_, err := c.ExecContext(ctx, `INSERT INTO backup_job_destinations(job_id, account_id, remote_dir) VALUES(?,?,?)`,
			id, d.AccountID, d.RemoteDir)
		if isForeignKey(err) {
			return bad("storage account %q not found", d.AccountID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// mapJobWriteErr memetakan kegagalan INSERT/UPDATE backup_jobs.
func mapJobWriteErr(err error) error {
	switch {
	case isUnique(err):
		return ErrNameTaken
	case isForeignKey(err):
		return bad("connection not found")
	}
	return err
}

func (s *Store) Create(ctx context.Context, in Input) (Job, error) {
	if err := normalize(&in); err != nil {
		return Job{}, err
	}
	id := uuid.NewString()
	enabled := in.Enabled == nil || *in.Enabled
	now := domain.FormatTime(s.now())
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		if err := checkReferences(ctx, c, in); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx,
			`INSERT INTO backup_jobs(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, in.Name, in.Description, string(in.Type), nullStr(in.ConnectionID), string(in.FilesConfig), *in.ZipLevel,
			nullStr(in.ScheduleCron), in.Timezone, boolInt(in.AllowOverlap), nullInt(in.RetentionKeepLast),
			nullInt(in.RetentionKeepDays), boolInt(enabled), now, now)
		if err != nil {
			return mapJobWriteErr(err)
		}
		return writeDestinations(ctx, c, id, in.Destinations)
	})
	if err != nil {
		return Job{}, err
	}
	s.changed()
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Job, error) {
	j, err := scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM backup_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	dests, err := s.loadDestinations(ctx, id)
	if err != nil {
		return Job{}, err
	}
	j.Destinations = dests[id]
	return j, nil
}

func (s *Store) list(ctx context.Context, where string) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM backup_jobs `+where+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	dests, err := s.loadDestinations(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Destinations = dests[out[i].ID]
	}
	return out, nil
}

func (s *Store) List(ctx context.Context) ([]Job, error) { return s.list(ctx, "") }

// ListScheduled mengembalikan job aktif yang punya jadwal.
func (s *Store) ListScheduled(ctx context.Context) ([]Job, error) {
	return s.list(ctx, "WHERE enabled = 1 AND schedule_cron IS NOT NULL AND schedule_cron <> ''")
}

// Update mengganti seluruh definisi job (semantik PUT) dan destinasinya secara atomik.
// Pengecualian: Input.Enabled == nil mempertahankan nilai enabled saat ini (dibaca di transaksi
// tulis yang sama); non-nil menimpanya. Ini berbeda dari Create, tempat nil berarti aktif.
func (s *Store) Update(ctx context.Context, id string, in Input) (Job, error) {
	if err := normalize(&in); err != nil {
		return Job{}, err
	}
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		var current int
		if err := c.QueryRowContext(ctx, `SELECT enabled FROM backup_jobs WHERE id = ?`, id).Scan(&current); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		enabled := current == 1
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if err := checkReferences(ctx, c, in); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx,
			`UPDATE backup_jobs SET name=?, description=?, job_type=?, connection_id=?, files_config_json=?, zip_level=?,
			 schedule_cron=?, timezone=?, allow_overlap=?, retention_keep_last=?, retention_keep_days=?, enabled=?, updated_at=?
			 WHERE id=?`,
			in.Name, in.Description, string(in.Type), nullStr(in.ConnectionID), string(in.FilesConfig), *in.ZipLevel,
			nullStr(in.ScheduleCron), in.Timezone, boolInt(in.AllowOverlap), nullInt(in.RetentionKeepLast),
			nullInt(in.RetentionKeepDays), boolInt(enabled), domain.FormatTime(s.now()), id)
		if err != nil {
			return mapJobWriteErr(err)
		}
		if _, err := c.ExecContext(ctx, `DELETE FROM backup_job_destinations WHERE job_id = ?`, id); err != nil {
			return err
		}
		return writeDestinations(ctx, c, id, in.Destinations)
	})
	if err != nil {
		return Job{}, err
	}
	s.changed()
	return s.Get(ctx, id)
}

// Delete menolak bila masih ada eksekusi queued/running (ErrBusy). Riwayat eksekusi ikut terhapus
// (cascade).
//
// PERINGATAN: menghapus job meng-cascade riwayat eksekusi dan record artefak di DB, tetapi TIDAK
// menghapus objek remote di storage; objek tersebut menjadi tidak terkelola (tak ada lagi record
// yang merujuknya, sehingga retensi tidak akan membersihkannya). Pemanggil/UI sebaiknya
// memperingatkan user sebelum menghapus. Pemeriksaan dan DELETE atomik; pelanggaran FK lain dipetakan ke InUseError kosong.
func (s *Store) Delete(ctx context.Context, id string) error {
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		var active int
		if err := c.QueryRowContext(ctx,
			`SELECT count(*) FROM backup_executions WHERE job_id = ? AND status IN ('queued','running')`, id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrBusy
		}
		res, err := c.ExecContext(ctx, `DELETE FROM backup_jobs WHERE id = ?`, id)
		if isForeignKey(err) {
			return &InUseError{}
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.changed()
	return nil
}
