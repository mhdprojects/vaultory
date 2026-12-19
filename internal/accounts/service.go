package accounts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"vaultory/internal/storage"
	"vaultory/internal/storage/gdrive"
	"vaultory/internal/storage/sftp"
)

// ErrBadState: state OAuth tidak dikenal, kedaluwarsa, atau sudah dipakai (API: 400).
var ErrBadState = errors.New("accounts: invalid or expired oauth state")

// ErrExchangeFailed: penukaran code OAuth ke token gagal (pesan asli tersanitasi, tidak untuk ditampilkan mentah).
var ErrExchangeFailed = errors.New("accounts: oauth token exchange failed")

// ErrScanFailed: koneksi/handshake/dial saat scan host key gagal (termasuk alamat diblokir dan timeout).
var ErrScanFailed = errors.New("accounts: host key scan failed")

const unreadableMessage = "stored credentials cannot be decrypted; re-enter them"

const testTimeout = 30 * time.Second

// isValidation: semua kegagalan validasi input membungkus ErrInvalid (API: 422).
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
// ErrInvalid (termasuk ErrProviderChange)→422, ErrBadState→400. Hasil test koneksi, termasuk
// HostKeyError, dikembalikan sebagai TestResult (bukan error).
type Service struct {
	store          *Store
	factory        ProviderFactory
	oauth          *OAuthStates
	gdriveRedirect string
	// exchange menukar code dengan refresh token; default gdrive.Exchange (diganti hanya oleh test).
	exchange func(ctx context.Context, cfg *oauth2.Config, code, verifier string) (string, error)
}

// NewService: gdriveRedirectURL adalah redirect URI Google Drive tetap dari konfigurasi server
// (terdaftar di Google Cloud Console); tidak pernah diturunkan dari data request.
func NewService(store *Store, factory ProviderFactory, gdriveRedirectURL string) *Service {
	return &Service{store: store, factory: factory, oauth: NewOAuthStates(), gdriveRedirect: gdriveRedirectURL,
		exchange: gdrive.Exchange}
}

func (s *Service) Store() *Store { return s.store }

// GDriveRedirectURL mengembalikan redirect URI OAuth Google Drive yang tetap dari konfigurasi server;
// URI inilah yang harus didaftarkan di Google Cloud Console.
func (s *Service) GDriveRedirectURL() string { return s.gdriveRedirect }

// scrub menyensor nilai rahasia dari pesan error (lihat storage.Secrets.Scrub).
func scrub(msg string, sec storage.Secrets) string { return sec.Scrub(msg) }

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

// Provider membangun provider penyimpanan dari akun tersimpan (tanpa I/O jaringan), mis. untuk download.
func (s *Service) Provider(ctx context.Context, id string) (storage.Provider, error) {
	a, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.factory.Build(ctx, a)
}

func (s *Service) Create(ctx context.Context, in Input) (Account, error) {
	if err := s.validate(ctx, in, in.Secrets); err != nil {
		return Account{}, err
	}
	return s.store.Create(ctx, in)
}

// Update: bila rahasia tersimpan tidak terbaca, rahasia lama dianggap kosong dan diganti input (perbaikan).
func (s *Service) Update(ctx context.Context, id string, in Input) (Account, error) {
	cur, err := s.store.get(ctx, id, true)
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
	res := TestResult{Message: truncateUTF8(scrub(err.Error(), sec), maxMessageLen)}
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
	a, err := s.store.get(ctx, id, true)
	if err != nil {
		return TestResult{}, err
	}
	var res TestResult
	if a.SecretsUnreadable {
		res = TestResult{Message: unreadableMessage}
	} else {
		res = s.runTest(ctx, a)
	}
	if err := s.store.RecordTest(ctx, id, res.OK, res.Message); err != nil {
		return res, err
	}
	return res, nil
}

// TestInput menguji konfigurasi yang belum disimpan (tidak dipersistensi). Bila id != "", rahasia
// tersimpan akun itu di-merge dengan rahasia input (field kosong memakai nilai tersimpan); akun yang
// tidak ada menghasilkan OK=false. Rahasia tersimpan yang tidak terbaca dianggap kosong.
func (s *Service) TestInput(ctx context.Context, id string, in Input) TestResult {
	secrets := in.Secrets
	if id != "" {
		cur, err := s.store.get(ctx, id, true)
		if errors.Is(err, ErrNotFound) {
			return TestResult{Message: "storage account not found"}
		}
		if err != nil {
			return TestResult{Message: "could not load stored account"}
		}
		if cur.Provider != in.Provider {
			return TestResult{Message: "provider cannot be changed"}
		}
		secrets = cur.Secrets.Merge(in.Secrets)
	}
	return s.runTest(ctx, Account{Provider: in.Provider, Config: in.Config, Secrets: secrets})
}

// ScanSFTPHostKey membaca host key server SFTP (lewat sftp.ScanHostKey/SafeDialer) untuk dikonfirmasi user.
// host/port tidak valid → ErrInvalid; kegagalan koneksi/handshake/dial → ErrScanFailed.
func (s *Service) ScanSFTPHostKey(ctx context.Context, host string, port int) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" || port < 1 || port > 65535 {
		return "", fmt.Errorf("%w: host and a port between 1 and 65535 are required", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	fp, err := sftp.ScanHostKey(ctx, host, port)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrScanFailed, truncateUTF8(err.Error(), maxMessageLen))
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
	refresh, err := s.exchange(ctx, oc, code, verifier)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrExchangeFailed, scrub(err.Error(), a.Secrets))
	}
	// Tulis hanya refresh token: nama/config bisa berubah selama exchange (hingga 30 detik).
	if err := s.store.MergeSecrets(ctx, id, storage.Secrets{RefreshToken: refresh}); err != nil {
		return "", err
	}
	return id, nil
}
