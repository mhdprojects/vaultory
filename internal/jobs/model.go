// Package jobs mengelola definisi job backup (sumber, jadwal, retensi, destinasi).
package jobs

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrNotFound  = errors.New("jobs: not found")
	ErrNameTaken = errors.New("jobs: name already in use")
	ErrBusy      = errors.New("jobs: job has queued or running executions")
	// ErrInvalid membungkus semua kegagalan validasi input (ValidationError membungkusnya).
	ErrInvalid = errors.New("jobs: invalid input")
)

type Type string

const (
	TypeDatabase Type = "database"
	TypeFiles    Type = "files"
)

type Destination struct {
	AccountID string `json:"account_id"`
	RemoteDir string `json:"remote_dir"`
}

// Job tidak pernah memuat rahasia: files_config hanya berisi path/aturan, dan koneksi database
// dirujuk lewat ID (password tetap di tabel koneksi, terenkripsi).
type Job struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Type              Type            `json:"job_type"`
	ConnectionID      string          `json:"connection_id,omitempty"`
	FilesConfig       json.RawMessage `json:"files_config,omitempty"`
	ZipLevel          int             `json:"zip_level"`
	ScheduleCron      string          `json:"schedule_cron"`
	Timezone          string          `json:"timezone"`
	AllowOverlap      bool            `json:"allow_overlap"`
	RetentionKeepLast *int            `json:"retention_keep_last"`
	RetentionKeepDays *int            `json:"retention_keep_days"`
	Enabled           bool            `json:"enabled"`
	Destinations      []Destination   `json:"destinations"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

// Input adalah payload create/update (semantik PUT: field kosong direset ke default).
type Input struct {
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Type              Type            `json:"job_type"`
	ConnectionID      string          `json:"connection_id"`
	FilesConfig       json.RawMessage `json:"files_config"`
	ZipLevel          *int            `json:"zip_level"`
	ScheduleCron      string          `json:"schedule_cron"`
	Timezone          string          `json:"timezone"`
	AllowOverlap      bool            `json:"allow_overlap"`
	RetentionKeepLast *int            `json:"retention_keep_last"`
	RetentionKeepDays *int            `json:"retention_keep_days"`
	Enabled           *bool           `json:"enabled"`
	Destinations      []Destination   `json:"destinations"`
}

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
func (e *ValidationError) Unwrap() error { return ErrInvalid }

// InUseError: job tidak bisa dihapus karena masih dirujuk record lain (pelanggaran FK RESTRICT).
type InUseError struct{ Refs []string }

func (e *InUseError) Error() string {
	if len(e.Refs) == 0 {
		return "job is still referenced by other records"
	}
	return "job is used by: " + strings.Join(e.Refs, ", ")
}

// UserMessage mengembalikan pesan aman untuk user (tanpa detail error tak terduga).
func UserMessage(err error) string {
	if err == nil {
		return ""
	}
	var inUse *InUseError
	var v *ValidationError
	switch {
	case errors.As(err, &v):
		return v.Msg
	case errors.As(err, &inUse):
		return inUse.Error()
	case errors.Is(err, ErrNameTaken):
		return "a job with this name already exists"
	case errors.Is(err, ErrNotFound):
		return "job not found"
	case errors.Is(err, ErrBusy):
		return "job has queued or running executions"
	case errors.Is(err, ErrInvalid):
		return "invalid input"
	}
	return "internal error"
}
