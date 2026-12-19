// Package executions menyimpan antrean persisten, siklus hidup eksekusi, artifact, status per-destinasi, dan log.
package executions

import (
	"errors"
	"time"

	"vaultory/internal/domain"
)

var (
	ErrNotFound          = errors.New("executions: not found")
	ErrJobNotFound       = errors.New("executions: job not found")
	ErrOverlap           = errors.New("executions: job already has a queued or running execution")
	ErrInvalidTransition = errors.New("executions: invalid status transition")
	ErrNoArtifact        = errors.New("executions: no staged artifact available for retry")
	ErrInvalidInput      = errors.New("executions: invalid input")
	ErrArtifactExists    = errors.New("executions: execution already has an artifact")
	ErrDestinationExists = errors.New("executions: destination already exists for this execution and account")
	ErrNotCancellable    = errors.New("executions: execution is not queued or running")
)

type Execution struct {
	ID             string         `json:"id"`
	JobID          string         `json:"job_id"`
	JobName        string         `json:"job_name,omitempty"`
	Trigger        domain.Trigger `json:"trigger_type"`
	Status         domain.Status  `json:"status"`
	Stage          domain.Stage   `json:"stage"`
	Attempt        int            `json:"attempt"`
	QueuedAt       time.Time      `json:"queued_at"`
	StartedAt      *time.Time     `json:"started_at"`
	FinishedAt     *time.Time     `json:"finished_at"`
	Error          string         `json:"error_message"`
	FilesCount     int64          `json:"files_count"`
	BytesProcessed int64          `json:"bytes_processed"`
	// DownloadDestID hanya terisi oleh List: destinasi Local yang sukses dan bisa diunduh (kosong bila tidak ada).
	DownloadDestID string `json:"download_dest_id,omitempty"`
}

type Filter struct {
	JobID    string
	Status   domain.Status
	Limit    int    // default 50, maks 200
	BeforeID string // keyset pagination: ambil yang lebih lama dari eksekusi ini
}

type Artifact struct {
	ID          string    `json:"id"`
	ExecutionID string    `json:"execution_id"`
	FileName    string    `json:"file_name"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	StagingPath string    `json:"-"` // kosong setelah dibersihkan
	Staged      bool      `json:"staged"`
	CreatedAt   time.Time `json:"created_at"`
}

type Destination struct {
	ID            string            `json:"id"`
	ExecutionID   string            `json:"execution_id"`
	AccountID     string            `json:"account_id"`
	AccountName   string            `json:"account_name"`
	Provider      string            `json:"provider"`
	ObjectKey     string            `json:"object_key"`
	Status        domain.DestStatus `json:"status"`
	Attempts      int               `json:"attempts"`
	NextRetryAt   *time.Time        `json:"next_retry_at"`
	BytesUploaded int64             `json:"bytes_uploaded"`
	Error         string            `json:"error_message"`
	StartedAt     *time.Time        `json:"started_at"`
	FinishedAt    *time.Time        `json:"finished_at"`
	DeletedAt     *time.Time        `json:"deleted_at"`
}

type DestSpec struct {
	AccountID string
	ObjectKey string
}

type LogEntry struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"ts"`
	Level   string    `json:"level"`
	Stage   string    `json:"stage"`
	Message string    `json:"message"`
}

// ObjectRef menunjuk objek sukses di satu destinasi (dipakai retention).
type ObjectRef struct {
	DestID      string
	ExecutionID string
	AccountID   string
	ObjectKey   string
	Created     time.Time
}
