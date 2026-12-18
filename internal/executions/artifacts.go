package executions

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

// maxStagedListed membatasi satu panggilan StagedArtifacts; sisanya diproses pada putaran pembersihan berikutnya.
const maxStagedListed = 1000

func validateArtifact(a *Artifact) error {
	if a.ExecutionID == "" {
		return fmt.Errorf("%w: execution id", ErrInvalidInput)
	}
	if a.FileName == "" || len(a.FileName) > 255 || strings.ContainsAny(a.FileName, "/\\\x00") || a.FileName == "." || a.FileName == ".." {
		return fmt.Errorf("%w: file name", ErrInvalidInput)
	}
	if a.SizeBytes < 0 {
		return fmt.Errorf("%w: size", ErrInvalidInput)
	}
	if b, err := hex.DecodeString(a.SHA256); err != nil || len(b) != 32 {
		return fmt.Errorf("%w: sha256", ErrInvalidInput)
	}
	a.SHA256 = strings.ToLower(a.SHA256)
	if strings.ContainsRune(a.StagingPath, 0) {
		return fmt.Errorf("%w: staging path", ErrInvalidInput)
	}
	return nil
}

// SaveArtifact mencatat artifact tunggal sebuah eksekusi. Eksekusi tidak ada -> ErrNotFound; sudah punya artifact ->
// ErrArtifactExists (retry memakai ulang artifact yang sama, tidak menyimpan baru). sha256 dinormalkan ke huruf kecil.
func (s *Store) SaveArtifact(ctx context.Context, a Artifact) (Artifact, error) {
	if err := validateArtifact(&a); err != nil {
		return Artifact{}, err
	}
	a.ID = uuid.NewString()
	a.CreatedAt = s.now()
	var staging any
	if a.StagingPath != "" {
		staging = a.StagingPath
	}
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		if _, err := currentStatus(ctx, c, a.ExecutionID); err != nil {
			return err
		}
		var n int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM backup_artifacts WHERE execution_id = ?`, a.ExecutionID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrArtifactExists
		}
		_, err := c.ExecContext(ctx,
			`INSERT INTO backup_artifacts(id, execution_id, file_name, size_bytes, sha256, staging_path, created_at) VALUES(?,?,?,?,?,?,?)`,
			a.ID, a.ExecutionID, a.FileName, a.SizeBytes, a.SHA256, staging, ts(a.CreatedAt))
		return err
	})
	if err != nil {
		return Artifact{}, err
	}
	a.Staged = a.StagingPath != ""
	return a, nil
}

// ArtifactFor mengembalikan nil bila eksekusi belum menghasilkan artifact.
func (s *Store) ArtifactFor(ctx context.Context, executionID string) (*Artifact, error) {
	var a Artifact
	var staging sql.NullString
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, execution_id, file_name, size_bytes, sha256, staging_path, created_at FROM backup_artifacts WHERE execution_id = ?`,
		executionID).Scan(&a.ID, &a.ExecutionID, &a.FileName, &a.SizeBytes, &a.SHA256, &staging, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.StagingPath = staging.String
	a.Staged = staging.Valid && staging.String != ""
	a.CreatedAt, _ = domain.ParseTime(created)
	return &a, nil
}

// ClearStaging menghapus referensi staging (file dihapus oleh pemanggil). Idempoten; tanpa artifact -> ErrNotFound.
func (s *Store) ClearStaging(ctx context.Context, executionID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE backup_artifacts SET staging_path = NULL WHERE execution_id = ?`, executionID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ClearStagingIfIdle menghapus referensi staging hanya bila eksekusinya tidak sedang queued/running, secara atomik.
// true bila referensi benar-benar dibersihkan (pemanggil boleh menghapus file); false bila eksekusi aktif,
// sudah bersih, atau tidak ada. Setelah ini Requeue gagal dengan ErrNoArtifact, sehingga file aman dihapus.
func (s *Store) ClearStagingIfIdle(ctx context.Context, executionID string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE backup_artifacts SET staging_path = NULL
		 WHERE execution_id = ? AND staging_path IS NOT NULL
		   AND EXISTS (SELECT 1 FROM backup_executions e WHERE e.id = backup_artifacts.execution_id
		               AND e.status NOT IN ('queued','running'))`, executionID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// StagedArtifacts mengembalikan artifact (paling lama dulu, maks 1000 per panggilan) yang masih ada di staging
// dan eksekusinya tidak sedang queued/running (untuk pembersihan berkala).
func (s *Store) StagedArtifacts(ctx context.Context) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, a.execution_id, a.file_name, a.size_bytes, a.sha256, a.staging_path, a.created_at
		 FROM backup_artifacts a JOIN backup_executions e ON e.id = a.execution_id
		 WHERE a.staging_path IS NOT NULL AND e.status NOT IN ('queued','running')
		 ORDER BY a.created_at, a.id LIMIT ?`, maxStagedListed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		var a Artifact
		var created string
		if err := rows.Scan(&a.ID, &a.ExecutionID, &a.FileName, &a.SizeBytes, &a.SHA256, &a.StagingPath, &created); err != nil {
			return nil, err
		}
		a.Staged = true
		a.CreatedAt, _ = domain.ParseTime(created)
		out = append(out, a)
	}
	return out, rows.Err()
}

type ArtifactItem struct {
	Artifact
	JobID                 string `json:"job_id"`
	JobName               string `json:"job_name"`
	DestinationsTotal     int    `json:"destinations_total"`
	DestinationsSucceeded int    `json:"destinations_succeeded"`
}

// ListArtifacts mengembalikan artifact terbaru lebih dulu, opsional per job. limit <=0 -> 50, maks 200.
func (s *Store) ListArtifacts(ctx context.Context, jobID string, limit int) ([]ArtifactItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q := `SELECT a.id, a.execution_id, a.file_name, a.size_bytes, a.sha256, a.staging_path, a.created_at, j.id, j.name,
		(SELECT count(*) FROM execution_destinations d WHERE d.execution_id = a.execution_id),
		(SELECT count(*) FROM execution_destinations d WHERE d.execution_id = a.execution_id AND d.status = 'succeeded' AND d.deleted_at IS NULL)
		FROM backup_artifacts a
		JOIN backup_executions e ON e.id = a.execution_id
		JOIN backup_jobs j ON j.id = e.job_id`
	var args []any
	if jobID != "" {
		q += ` WHERE j.id = ?`
		args = append(args, jobID)
	}
	q += ` ORDER BY a.created_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactItem
	for rows.Next() {
		var it ArtifactItem
		var staging sql.NullString
		var created string
		if err := rows.Scan(&it.ID, &it.ExecutionID, &it.FileName, &it.SizeBytes, &it.SHA256, &staging, &created,
			&it.JobID, &it.JobName, &it.DestinationsTotal, &it.DestinationsSucceeded); err != nil {
			return nil, err
		}
		it.StagingPath = staging.String
		it.Staged = staging.Valid && staging.String != ""
		it.CreatedAt, _ = domain.ParseTime(created)
		out = append(out, it)
	}
	return out, rows.Err()
}

// TrackedBytes: total ukuran salinan yang tersimpan (per destinasi sukses yang belum dihapus retention).
func (s *Store) TrackedBytes(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT sum(a.size_bytes) FROM execution_destinations d JOIN backup_artifacts a ON a.execution_id = d.execution_id
		 WHERE d.status = 'succeeded' AND d.deleted_at IS NULL`).Scan(&n)
	return n.Int64, err
}
