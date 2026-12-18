package accounts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"vaultory/internal/storage"
	"vaultory/internal/storage/ftp"
	"vaultory/internal/storage/gdrive"
	"vaultory/internal/storage/local"
	"vaultory/internal/storage/objstore"
	"vaultory/internal/storage/sftp"
)

// ProviderFactory dipakai worker/retention untuk mendapatkan provider dari sebuah akun.
type ProviderFactory interface {
	Build(ctx context.Context, a Account) (storage.Provider, error)
}

type Factory struct{}

func NewFactory() *Factory { return &Factory{} }

// strictDecode menolak field tak dikenal dan data tambahan setelah objek JSON pertama.
func strictDecode(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid config: unexpected data after JSON value")
	}
	return nil
}

// Build membuat provider baru dari akun. Tidak melakukan I/O jaringan; konfigurasi tidak valid → error.
func (Factory) Build(ctx context.Context, a Account) (storage.Provider, error) {
	switch a.Provider {
	case ProviderLocal:
		var c local.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := local.New(c, a.Secrets)
		if err != nil {
			return nil, err // jangan bungkus *local.Provider nil ke dalam interface non-nil
		}
		return p, nil
	case ProviderS3:
		var c objstore.S3Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := objstore.NewS3(c, a.Secrets)
		if err != nil {
			return nil, err
		}
		return p, nil
	case ProviderR2:
		var c objstore.R2Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := objstore.NewR2(c, a.Secrets)
		if err != nil {
			return nil, err
		}
		return p, nil
	case ProviderSFTP:
		var c sftp.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := sftp.New(c, a.Secrets)
		if err != nil {
			return nil, err
		}
		return p, nil
	case ProviderFTP:
		var c ftp.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := ftp.New(c, a.Secrets)
		if err != nil {
			return nil, err
		}
		return p, nil
	case ProviderGDrive:
		var c gdrive.Config
		if err := strictDecode(a.Config, &c); err != nil {
			return nil, err
		}
		p, err := gdrive.New(c, a.Secrets)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	return nil, fmt.Errorf("unsupported storage provider %q", a.Provider)
}
