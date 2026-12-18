// Package connections mengelola profil koneksi database (PostgreSQL/MySQL/MariaDB).
package connections

import (
	"errors"
	"strings"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/health"
)

var (
	ErrNotFound  = errors.New("connections: not found")
	ErrNameTaken = errors.New("connections: name already in use")
	// ErrInvalid membungkus semua kegagalan validasi input (ValidationError membungkusnya).
	ErrInvalid = errors.New("connections: invalid input")
	// ErrSecretsUnreadable: password_enc gagal didekripsi (korup / kunci salah). Perbaiki dengan
	// Update yang mengisi ulang password. Semantik sama dengan accounts.ErrSecretsUnreadable
	// (didefinisikan terpisah agar paket ini tidak mengimpor accounts/storage).
	ErrSecretsUnreadable = errors.New("connections: stored password cannot be decrypted")
)

type Connection struct {
	ID       string
	Name     string
	Type     domain.DBType
	Host     string
	Port     int
	Username string
	// Password terdekripsi; hanya untuk runtime. Jangan di-serialize ke klien (pakai Public()).
	Password string `json:"-"`
	// PasswordUnreadable true bila password tersimpan tidak bisa didekripsi (Password kosong).
	PasswordUnreadable    bool `json:"-"`
	Database              string
	TLSMode               string
	ToolDir               string
	HealthEnabled         bool
	HealthIntervalSeconds int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Input adalah payload create/update. Pada update, Password kosong = tidak diubah
// (menghapus password tidak didukung; password wajib ada saat create).
type Input struct {
	Name                  string        `json:"name"`
	Type                  domain.DBType `json:"db_type"`
	Host                  string        `json:"host"`
	Port                  int           `json:"port"`
	Username              string        `json:"username"`
	Password              string        `json:"password"`
	Database              string        `json:"database_name"`
	TLSMode               string        `json:"tls_mode"`
	ToolDir               string        `json:"tool_dir"`
	HealthEnabled         *bool         `json:"health_enabled"`
	HealthIntervalSeconds int           `json:"health_interval_seconds"`
}

type Public struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Type                  domain.DBType `json:"db_type"`
	Host                  string        `json:"host"`
	Port                  int           `json:"port"`
	Username              string        `json:"username"`
	PasswordSet           bool          `json:"password_set"`
	PasswordUnreadable    bool          `json:"password_unreadable"`
	Database              string        `json:"database_name"`
	TLSMode               string        `json:"tls_mode"`
	ToolDir               string        `json:"tool_dir"`
	HealthEnabled         bool          `json:"health_enabled"`
	HealthIntervalSeconds int           `json:"health_interval_seconds"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
}

func (c Connection) Public() Public {
	return Public{ID: c.ID, Name: c.Name, Type: c.Type, Host: c.Host, Port: c.Port, Username: c.Username,
		PasswordSet: c.Password != "" || c.PasswordUnreadable, PasswordUnreadable: c.PasswordUnreadable,
		Database: c.Database, TLSMode: c.TLSMode, ToolDir: c.ToolDir,
		HealthEnabled: c.HealthEnabled, HealthIntervalSeconds: c.HealthIntervalSeconds,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// Target berisi password terdekripsi; hanya untuk runtime, jangan di-log atau di-serialize.
func (c Connection) Target() domain.DBTarget {
	return domain.DBTarget{Type: c.Type, Host: c.Host, Port: c.Port, User: c.Username, Password: c.Password,
		Database: c.Database, TLSMode: c.TLSMode, ToolDir: c.ToolDir}
}

// TargetFromInput membangun target dari payload yang belum disimpan (untuk "test koneksi").
// Input tidak divalidasi di sini dan default port tidak diterapkan.
func TargetFromInput(in Input) domain.DBTarget {
	return domain.DBTarget{Type: in.Type, Host: in.Host, Port: in.Port, User: in.Username, Password: in.Password,
		Database: in.Database, TLSMode: in.TLSMode, ToolDir: in.ToolDir}
}

// Monitored dipakai health monitor. Alias dari health.Monitored (health tidak boleh mengimpor
// connections karena connections mengimpor health) sehingga *Store memenuhi health.Source.
type Monitored = health.Monitored

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
func (e *ValidationError) Unwrap() error { return ErrInvalid }

// InUseError: koneksi dipakai job (Jobs terisi) atau diblokir FK lain (Jobs kosong).
type InUseError struct{ Jobs []string }

func (e *InUseError) Error() string {
	if len(e.Jobs) == 0 {
		return "connection is still referenced by other records"
	}
	return "connection is used by: " + strings.Join(e.Jobs, ", ")
}

// UserMessage mengembalikan pesan aman untuk user (tanpa detail error tak terduga).
func UserMessage(err error) string {
	if err == nil {
		return ""
	}
	var inUse *InUseError
	var v *ValidationError
	switch {
	case errors.As(err, &inUse):
		return inUse.Error()
	case errors.As(err, &v):
		return v.Msg
	case errors.Is(err, ErrSecretsUnreadable):
		return "stored password cannot be decrypted; re-enter it"
	case errors.Is(err, ErrNameTaken):
		return "a connection with this name already exists"
	case errors.Is(err, ErrNotFound):
		return "connection not found"
	case errors.Is(err, ErrInvalid):
		return "invalid input"
	}
	return "internal error"
}
