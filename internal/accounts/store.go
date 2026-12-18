package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

var (
	ErrNotFound  = errors.New("accounts: not found")
	ErrNameTaken = errors.New("accounts: name already in use")
)

// InUseError dikembalikan saat akun masih dipakai job.
type InUseError struct{ Jobs []string }

func (e *InUseError) Error() string {
	return "storage account is used by: " + strings.Join(e.Jobs, ", ")
}

type Store struct {
	db  *sql.DB
	box *secret.Box
	now func() time.Time
}

func NewStore(db *sql.DB, box *secret.Box) *Store { return &Store{db: db, box: box, now: time.Now} }

const cols = `id, name, provider, config_json, secrets_enc, created_at, updated_at, last_test_at, last_test_ok, last_test_message`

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

func (s *Store) scan(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var prov, cfg, enc, created, updated string
	var testAt sql.NullString
	var testOK sql.NullInt64
	if err := row.Scan(&a.ID, &a.Name, &prov, &cfg, &enc, &created, &updated, &testAt, &testOK, &a.LastTestMessage); err != nil {
		return Account{}, err
	}
	a.Provider = Provider(prov)
	a.Config = json.RawMessage(cfg)
	var err error
	if a.Secrets, err = s.decrypt(enc); err != nil {
		return Account{}, fmt.Errorf("account %s: %w", a.Name, err)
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

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Store) Create(ctx context.Context, in Input) (Account, error) {
	enc, err := s.encrypt(in.Secrets)
	if err != nil {
		return Account{}, err
	}
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	cfg := string(in.Config)
	if cfg == "" {
		cfg = "{}"
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO storage_accounts(id,name,provider,config_json,secrets_enc,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, in.Name, string(in.Provider), cfg, enc, now, now)
	if isUnique(err) {
		return Account{}, ErrNameTaken
	}
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Account, error) {
	a, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM storage_accounts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func (s *Store) List(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM storage_accounts ORDER BY provider, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Update mengganti nama dan config; rahasia di-merge (field kosong dipertahankan). Provider tidak boleh berubah.
func (s *Store) Update(ctx context.Context, id string, in Input) (Account, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	if in.Provider != cur.Provider {
		return Account{}, errors.New("accounts: provider cannot be changed")
	}
	enc, err := s.encrypt(cur.Secrets.Merge(in.Secrets))
	if err != nil {
		return Account{}, err
	}
	cfg := string(in.Config)
	if cfg == "" {
		cfg = "{}"
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE storage_accounts SET name=?, config_json=?, secrets_enc=?, updated_at=? WHERE id=?`,
		in.Name, cfg, enc, domain.FormatTime(s.now()), id)
	if isUnique(err) {
		return Account{}, ErrNameTaken
	}
	if err != nil {
		return Account{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Delete(ctx context.Context, id string) error {
	rows, err := s.db.QueryContext(ctx,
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
	if len(jobs) > 0 {
		return &InUseError{Jobs: jobs}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM storage_accounts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RecordTest(ctx context.Context, id string, ok bool, message string) error {
	v := 0
	if ok {
		v = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE storage_accounts SET last_test_at=?, last_test_ok=?, last_test_message=? WHERE id=?`,
		domain.FormatTime(s.now()), v, message, id)
	return err
}
