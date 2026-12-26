package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"vaultory/internal/domain"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

var (
	ErrNotFound  = errors.New("accounts: not found")
	ErrNameTaken = errors.New("accounts: name already in use")
	// ErrInvalid membungkus semua kegagalan validasi input (API: 422).
	ErrInvalid = errors.New("accounts: invalid input")
	// ErrSecretsUnreadable: secrets_enc gagal didekripsi (korup / kunci salah). Perbaiki dengan Update
	// yang mengisi ulang rahasia.
	ErrSecretsUnreadable = errors.New("accounts: stored secrets cannot be decrypted")
	// ErrProviderChange dikembalikan saat Update mencoba mengganti provider; membungkus ErrInvalid.
	ErrProviderChange = fmt.Errorf("%w: provider cannot be changed", ErrInvalid)
)

// InUseError dikembalikan saat akun masih dipakai job (Jobs terisi) atau
// masih direferensikan riwayat eksekusi (Jobs kosong).
type InUseError struct{ Jobs []string }

func (e *InUseError) Error() string {
	if len(e.Jobs) == 0 {
		return "storage account is referenced by backup run history"
	}
	return "storage account is used by: " + strings.Join(e.Jobs, ", ")
}

type Store struct {
	db  *sql.DB
	box *secret.Box
	now func() time.Time
}

func NewStore(db *sql.DB, box *secret.Box) *Store { return &Store{db: db, box: box, now: time.Now} }

const maxNameLen = 64

const cols = `id, name, provider, config_json, secrets_enc, created_at, updated_at, last_test_at, last_test_ok, last_test_message, retention_days`

func (s *Store) encrypt(sec storage.Secrets) (string, error) {
	if sec.IsEmpty() {
		return "", nil
	}
	b, err := json.Marshal(sec)
	if err != nil {
		return "", err
	}
	return s.box.Encrypt(b)
}

func (s *Store) decrypt(enc string) (storage.Secrets, error) {
	var sec storage.Secrets
	if enc == "" {
		return sec, nil
	}
	b, err := s.box.Decrypt(enc)
	if err != nil {
		return sec, err
	}
	return sec, json.Unmarshal(b, &sec)
}

// scan membaca satu baris. Bila tolerant, kegagalan dekripsi rahasia tidak menggagalkan
// pemanggilan: Secrets dikosongkan dan SecretsUnreadable di-set.
func (s *Store) scan(row interface{ Scan(...any) error }, tolerant bool) (Account, error) {
	var a Account
	var prov, cfg, enc, created, updated string
	var testAt sql.NullString
	var testOK sql.NullInt64
	if err := row.Scan(&a.ID, &a.Name, &prov, &cfg, &enc, &created, &updated, &testAt, &testOK, &a.LastTestMessage, &a.RetentionDays); err != nil {
		return Account{}, err
	}
	a.Provider = Provider(prov)
	a.Config = json.RawMessage(cfg)
	var err error
	if a.Secrets, err = s.decrypt(enc); err != nil {
		if !tolerant {
			return Account{}, fmt.Errorf("account %s: %w: %w", a.Name, ErrSecretsUnreadable, err)
		}
		a.Secrets = storage.Secrets{}
		a.SecretsUnreadable = true
	}
	a.CreatedAt, _ = domain.ParseTime(created)
	a.UpdatedAt, _ = domain.ParseTime(updated)
	if testAt.Valid {
		t, _ := domain.ParseTime(testAt.String)
		a.LastTestAt = &t
	}
	if testOK.Valid {
		ok := testOK.Int64 == 1
		a.LastTestOK = &ok
	}
	return a, nil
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

// validate memeriksa input; mengembalikan nama yang sudah di-trim dan config ternormalisasi
// (kosong menjadi "{}"). Config harus berupa JSON object.
func validate(in Input) (name, cfg string, err error) {
	name = strings.TrimSpace(in.Name)
	if name == "" {
		return "", "", fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if utf8.RuneCountInString(name) > maxNameLen {
		return "", "", fmt.Errorf("%w: name must be at most %d characters", ErrInvalid, maxNameLen)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", "", fmt.Errorf("%w: name contains control characters", ErrInvalid)
		}
	}
	if !in.Provider.Valid() {
		return "", "", fmt.Errorf("%w: unknown provider %q", ErrInvalid, in.Provider)
	}
	cfg = strings.TrimSpace(string(in.Config))
	if cfg == "" {
		cfg = "{}"
	}
	var obj map[string]json.RawMessage
	if !json.Valid([]byte(cfg)) || json.Unmarshal([]byte(cfg), &obj) != nil || obj == nil {
		return "", "", fmt.Errorf("%w: config must be a JSON object", ErrInvalid)
	}
	if in.RetentionDays != nil && (*in.RetentionDays < 0 || *in.RetentionDays > MaxRetentionDays) {
		return "", "", fmt.Errorf("%w: retention_days must be between 0 and %d (0 = never delete)", ErrInvalid, MaxRetentionDays)
	}
	return name, cfg, nil
}

// withWriteTx menjalankan fn dalam transaksi BEGIN IMMEDIATE (write lock diambil di awal,
// menunggu sesuai busy_timeout) sehingga read-modify-write tidak berinterleave dengan penulis lain.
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

func (s *Store) Create(ctx context.Context, in Input) (Account, error) {
	name, cfg, err := validate(in)
	if err != nil {
		return Account{}, err
	}
	enc, err := s.encrypt(in.Secrets)
	if err != nil {
		return Account{}, err
	}
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	days := DefaultRetentionDays
	if in.RetentionDays != nil {
		days = *in.RetentionDays
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO storage_accounts(id,name,provider,config_json,secrets_enc,created_at,updated_at,retention_days) VALUES(?,?,?,?,?,?,?,?)`,
		id, name, string(in.Provider), cfg, enc, now, now, days)
	if isUnique(err) {
		return Account{}, ErrNameTaken
	}
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Account, error) { return s.get(ctx, id, false) }

// RetentionDays membaca retensi akun tanpa mendekripsi rahasia (tetap bisa dibaca walau rahasia korup).
func (s *Store) RetentionDays(ctx context.Context, id string) (int, error) {
	var d int
	err := s.db.QueryRowContext(ctx, `SELECT retention_days FROM storage_accounts WHERE id = ?`, id).Scan(&d)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return d, err
}

// get: bila tolerant, rahasia yang tidak terbaca tidak menggagalkan (Secrets kosong, SecretsUnreadable true).
func (s *Store) get(ctx context.Context, id string, tolerant bool) (Account, error) {
	a, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM storage_accounts WHERE id = ?`, id), tolerant)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

// List mengembalikan semua akun; akun dengan rahasia yang tidak terbaca tetap muncul
// dengan SecretsUnreadable = true.
func (s *Store) List(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM storage_accounts ORDER BY provider, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := s.scan(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Update mengganti nama dan config; rahasia di-merge (field kosong dipertahankan; bila rahasia lama
// tidak terbaca, rahasia diganti seluruhnya oleh input). Provider tidak boleh berubah.
// Read-modify-write berjalan dalam satu transaksi write agar tidak menimpa update konkuren.
func (s *Store) Update(ctx context.Context, id string, in Input) (Account, error) {
	name, cfg, err := validate(in)
	if err != nil {
		return Account{}, err
	}
	err = s.withWriteTx(ctx, func(c *sql.Conn) error {
		// tolerant: akun dengan rahasia tak terbaca boleh diperbaiki; rahasia lama dianggap kosong.
		cur, err := s.scan(c.QueryRowContext(ctx, `SELECT `+cols+` FROM storage_accounts WHERE id = ?`, id), true)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Provider != cur.Provider {
			return ErrProviderChange
		}
		enc, err := s.encrypt(cur.Secrets.Merge(in.Secrets))
		if err != nil {
			return err
		}
		days := cur.RetentionDays // nil = tidak diubah
		if in.RetentionDays != nil {
			days = *in.RetentionDays
		}
		_, err = c.ExecContext(ctx,
			`UPDATE storage_accounts SET name=?, config_json=?, secrets_enc=?, retention_days=?, updated_at=? WHERE id=?`,
			name, cfg, enc, days, domain.FormatTime(s.now()), id)
		if isUnique(err) {
			return ErrNameTaken
		}
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

// Delete menghapus akun; pengecekan pemakaian dan DELETE dilakukan atomik. Pelanggaran FK
// (mis. riwayat eksekusi di execution_destinations) dipetakan ke InUseError tanpa daftar job.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		rows, err := c.QueryContext(ctx,
			`SELECT j.name FROM backup_job_destinations d JOIN backup_jobs j ON j.id = d.job_id
			 WHERE d.account_id = ? ORDER BY j.name`, id)
		if err != nil {
			return err
		}
		var jobs []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			jobs = append(jobs, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(jobs) > 0 {
			return &InUseError{Jobs: jobs}
		}
		res, err := c.ExecContext(ctx, `DELETE FROM storage_accounts WHERE id = ?`, id)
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
}

// MergeSecrets menggabungkan hanya field rahasia non-kosong ke rahasia tersimpan dan menaikkan
// updated_at; nama dan config tidak disentuh. Gagal dengan ErrSecretsUnreadable bila rahasia lama rusak.
func (s *Store) MergeSecrets(ctx context.Context, id string, sec storage.Secrets) error {
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		cur, err := s.scan(c.QueryRowContext(ctx, `SELECT `+cols+` FROM storage_accounts WHERE id = ?`, id), false)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		enc, err := s.encrypt(cur.Secrets.Merge(sec))
		if err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, `UPDATE storage_accounts SET secrets_enc=?, updated_at=? WHERE id=?`,
			enc, domain.FormatTime(s.now()), id)
		return err
	})
}

func (s *Store) RecordTest(ctx context.Context, id string, ok bool, message string) error {
	message = truncateUTF8(message, maxMessageLen)
	v := 0
	if ok {
		v = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE storage_accounts SET last_test_at=?, last_test_ok=?, last_test_message=? WHERE id=?`,
		domain.FormatTime(s.now()), v, message, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
