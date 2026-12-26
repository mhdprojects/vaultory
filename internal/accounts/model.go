// Package accounts mengelola banyak akun storage (beberapa per provider) dan membangun provider darinya.
package accounts

import (
	"encoding/json"
	"time"

	"vaultory/internal/storage"
)

type Provider string

const (
	ProviderLocal  Provider = "local"
	ProviderFTP    Provider = "ftp"
	ProviderSFTP   Provider = "sftp"
	ProviderGDrive Provider = "gdrive"
	ProviderS3     Provider = "s3"
	ProviderR2     Provider = "r2"
)

// Retensi per akun: objek backup di akun ini yang lebih tua dari RetentionDays hari dihapus otomatis.
const (
	DefaultRetentionDays = 7
	MaxRetentionDays     = 36500
)

func (p Provider) Valid() bool {
	switch p {
	case ProviderLocal, ProviderFTP, ProviderSFTP, ProviderGDrive, ProviderS3, ProviderR2:
		return true
	}
	return false
}

// Account memuat rahasia yang sudah didekripsi; jangan pernah men-serialize langsung ke klien (gunakan Public).
type Account struct {
	ID              string
	Name            string
	Provider        Provider
	Config          json.RawMessage
	Secrets         storage.Secrets `json:"-"` // never serialize plaintext secrets
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastTestAt      *time.Time
	LastTestOK      *bool
	LastTestMessage string
	// SecretsUnreadable true bila secrets_enc gagal didekripsi (korup / kunci salah); Secrets kosong.
	SecretsUnreadable bool
	// RetentionDays: umur maksimum (hari) backup di akun ini; 0 = nonaktif (tidak pernah dihapus).
	RetentionDays int
}

// Input adalah payload create/update. Pada update, field rahasia kosong = tidak diubah.
type Input struct {
	Name     string          `json:"name"`
	Provider Provider        `json:"provider"`
	Config   json.RawMessage `json:"config"`
	Secrets  storage.Secrets `json:"secrets"`
	// RetentionDays opsional: nil → default (7) saat create, tidak diubah saat update. 0 = nonaktif.
	RetentionDays *int `json:"retention_days,omitempty"`
}

type PublicAccount struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Provider          Provider        `json:"provider"`
	Config            json.RawMessage `json:"config"`
	SecretsSet        map[string]bool `json:"secrets_set"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	LastTestAt        *time.Time      `json:"last_test_at"`
	LastTestOK        *bool           `json:"last_test_ok"`
	LastTestMessage   string          `json:"last_test_message"`
	SecretsUnreadable bool            `json:"secrets_unreadable"`
	RetentionDays     int             `json:"retention_days"`
}

func (a Account) Public() PublicAccount {
	return PublicAccount{
		ID: a.ID, Name: a.Name, Provider: a.Provider, Config: a.Config, SecretsSet: a.Secrets.Set(),
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		LastTestAt: a.LastTestAt, LastTestOK: a.LastTestOK, LastTestMessage: a.LastTestMessage,
		SecretsUnreadable: a.SecretsUnreadable, RetentionDays: a.RetentionDays,
	}
}
