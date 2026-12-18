package accounts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"vaultory/internal/storage"
	"vaultory/internal/storage/gdrive"
	"vaultory/internal/storage/sftp"
)

// ErrBadState: state OAuth tidak dikenal, kedaluwarsa, atau sudah dipakai (API: 400).
var ErrBadState = errors.New("accounts: invalid or expired oauth state")

const testTimeout = 30 * time.Second

// isValidation: semua kegagalan validasi input membungkus ErrInvalid (API: 400).
func isValidation(err error) bool { return errors.Is(err, ErrInvalid) }

// TestResult adalah hasil test koneksi. Message tidak pernah memuat rahasia.
type TestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	// Terisi bila SFTP butuh konfirmasi host key (HostKeyMismatch bila host key berubah).
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
	HostKeyMismatch    bool   `json:"host_key_mismatch,omitempty"`
}

// Service. Pemetaan error untuk API: ErrNotFound→404, ErrNameTaken/*InUseError→409,
// ErrInvalid (termasuk ErrProviderChange)/ErrBadState→400. Hasil test koneksi, termasuk
// HostKeyError, dikembalikan sebagai TestResult (bukan error).
type Service struct {
	store          *Store
	factory        ProviderFactory
	oauth          *OAuthStates
	gdriveRedirect string
}

// NewService: gdriveRedirectURL adalah redirect URI Google Drive tetap dari konfigurasi server
// (terdaftar di Google Cloud Console); tidak pernah diturunkan dari data request.
func NewService(store *Store, factory ProviderFactory, gdriveRedirectURL string) *Service {
	return &Service{store: store, factory: factory, oauth: NewOAuthStates(), gdriveRedirect: gdriveRedirectURL}
}

func (s *Service) Store() *Store { return s.store }

// scrub menyensor nilai rahasia dari pesan error.
func scrub(msg string, sec storage.Secrets) string {
	for _, v := range []string{sec.Password, sec.PrivateKey, sec.Passphrase, sec.ClientSecret, sec.RefreshToken, sec.AccessKey, sec.SecretKey} {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "[REDACTED]")
		}
	}
	return msg
}

// validate memeriksa input dan membangun provider (tanpa jaringan) agar config sampah ditolak sebelum disimpan.
func (s *Service) validate(ctx context.Context, in Input, secrets storage.Secrets) error {
	if _, _, err := validate(in); err != nil {
		return err
	}
	if _, err := s.factory.Build(ctx, Account{Provider: in.Provider, Config: in.Config, Secrets: secrets}); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, scrub(err.Error(), secrets))
	}
	return nil
}

func (s *Service) List(ctx context.Context) ([]Account, error) { return s.store.List(ctx) }
func (s *Service) Get(ctx context.Context, id string) (Account, error) {
	return s.store.Get(ctx, id)
}

func (s *Service) Create(ctx context.Context, in Input) (Account, error) {
	if err := s.validate(ctx, in, in.Secrets); err != nil {
		return Account{}, err
	}
	return s.store.Create(ctx, in)
}

func (s *Service) Update(ctx context.Context, id string, in Input) (Account, error) {
	cur, err := s.store.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	if in.Provider != cur.Provider {
		return Account{}, ErrProviderChange
	}
	if err := s.validate(ctx, in, cur.Secrets.Merge(in.Secrets)); err != nil {
		return Account{}, err
	}
	return s.store.Update(ctx, id, in)
}

func (s *Service) Delete(ctx context.Context, id string) error { return s.store.Delete(ctx, id) }

func failure(err error, sec storage.Secrets) TestResult {
	res := TestResult{Message: scrub(err.Error(), sec)}
	var hk *storage.HostKeyError
	if errors.As(err, &hk) {
		res.HostKeyFingerprint, res.HostKeyMismatch = hk.Fingerprint, hk.Mismatch
	}
	return res
}

func (s *Service) runTest(ctx context.Context, a Account) TestResult {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	p, err := s.factory.Build(ctx, a)
	if err != nil {
		return failure(err, a.Secrets)
	}
	if err := p.Test(ctx); err != nil {
		return failure(err, a.Secrets)
	}
	return TestResult{OK: true, Message: "OK"}
}

// Test menguji akun tersimpan dan mencatat hasilnya.
func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	a, err := s.store.Get(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	res := s.runTest(ctx, a)
	if err := s.store.RecordTest(ctx, id, res.OK, res.Message); err != nil {
		return res, err
	}
	return res, nil
}

// TestInput menguji konfigurasi yang belum disimpan (tidak dipersistensi).
func (s *Service) TestInput(ctx context.Context, in Input) TestResult {
	return s.runTest(ctx, Account{Provider: in.Provider, Config: in.Config, Secrets: in.Secrets})
}

// ScanSFTPHostKey membaca host key server SFTP (lewat sftp.ScanHostKey/SafeDialer) untuk dikonfirmasi user.
func (s *Service) ScanSFTPHostKey(ctx context.Context, host string, port int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	fp, err := sftp.ScanHostKey(ctx, host, port)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	return fp, nil
}

func (s *Service) gdriveAccount(ctx context.Context, id string) (Account, gdrive.Config, error) {
	a, err := s.store.Get(ctx, id)
	if err != nil {
		return Account{}, gdrive.Config{}, err
	}
	if a.Provider != ProviderGDrive {
		return Account{}, gdrive.Config{}, fmt.Errorf("%w: account is not a Google Drive account", ErrInvalid)
	}
	var cfg gdrive.Config
	if err := strictDecode(a.Config, &cfg); err != nil {
		return Account{}, gdrive.Config{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	return a, cfg, nil
}

// GDriveAuthURL membuat URL persetujuan Google dengan state sekali pakai yang terikat ke akun dan
// PKCE (S256). Redirect URL hanya berasal dari konfigurasi service.
func (s *Service) GDriveAuthURL(ctx context.Context, id string) (string, error) {
	if s.gdriveRedirect == "" {
		return "", fmt.Errorf("%w: google drive redirect url is not configured", ErrInvalid)
	}
	a, cfg, err := s.gdriveAccount(ctx, id)
	if err != nil {
		return "", err
	}
	oc := gdrive.OAuthConfig(cfg.ClientID, a.Secrets.ClientSecret, s.gdriveRedirect)
	state, verifier := s.oauth.New(id)
	return gdrive.AuthCodeURL(oc, state, gdrive.PKCEOption(verifier)), nil
}

// GDriveCallback menukar code dengan refresh token dan menyimpannya (terenkripsi) pada akun terkait.
// Mengembalikan id akun.
func (s *Service) GDriveCallback(ctx context.Context, state, code string) (string, error) {
	id, verifier, ok := s.oauth.Consume(state)
	if !ok {
		return "", ErrBadState
	}
	if code == "" {
		return "", fmt.Errorf("%w: missing authorization code", ErrInvalid)
	}
	a, cfg, err := s.gdriveAccount(ctx, id)
	if err != nil {
		return "", err
	}
	oc := gdrive.OAuthConfig(cfg.ClientID, a.Secrets.ClientSecret, s.gdriveRedirect)
	// gdrive.Exchange memakai http.Client SafeDialer, mengirim PKCE verifier, menolak respons tanpa
	// refresh token, dan mengembalikan error tersanitasi (tanpa client secret/token).
	refresh, err := gdrive.Exchange(ctx, oc, code, verifier)
	if err != nil {
		return "", fmt.Errorf("token exchange failed: %w", err)
	}
	_, err = s.store.Update(ctx, id, Input{Name: a.Name, Provider: a.Provider, Config: a.Config,
		Secrets: storage.Secrets{RefreshToken: refresh}})
	return id, err
}
