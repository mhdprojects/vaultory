package connections

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"vaultory/internal/domain"
	"vaultory/internal/health"
	"vaultory/internal/secret"
)

type Store struct {
	db  *sql.DB
	box *secret.Box
	now func() time.Time
}

func NewStore(db *sql.DB, box *secret.Box) *Store { return &Store{db: db, box: box, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

func bad(format string, a ...any) error { return &ValidationError{Msg: fmt.Sprintf(format, a...)} }

func hasControl(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 }

// Normalize mengembalikan salinan Input yang sudah di-trim, diberi default, dan divalidasi
// (fail-closed); Input pemanggil tidak diubah. Error berupa *ValidationError (membungkus ErrInvalid).
// requirePassword true untuk create / test koneksi.
func Normalize(in Input, requirePassword bool) (Input, error) {
	if err := normalize(&in, requirePassword); err != nil {
		return Input{}, err
	}
	return in, nil
}

// normalize menerapkan default dan memvalidasi in di tempat. requirePassword true saat create.
func normalize(in *Input, requirePassword bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if l := utf8.RuneCountInString(in.Name); l < 1 || l > 64 {
		return bad("name must be 1-64 characters")
	}
	if hasControl(in.Name) {
		return bad("name contains control characters")
	}
	if !in.Type.Valid() {
		return bad("db_type must be postgres, mysql or mariadb")
	}
	if in.Port == 0 {
		if in.Type == domain.Postgres {
			in.Port = 5432
		} else {
			in.Port = 3306
		}
	}
	if in.Port < 1 || in.Port > 65535 {
		return bad("port must be between 1 and 65535")
	}
	if strings.TrimSpace(in.Host) == "" {
		return bad("host is required")
	}
	if strings.IndexFunc(in.Host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return bad("host contains invalid characters")
	}
	for _, f := range []struct{ name, v string }{{"host", in.Host}, {"username", in.Username}, {"database_name", in.Database}} {
		if strings.TrimSpace(f.v) == "" {
			return bad("%s is required", f.name)
		}
		if hasControl(f.v) {
			return bad("%s contains invalid characters", f.name)
		}
		if strings.HasPrefix(f.v, "-") {
			return bad("%s must not start with '-'", f.name)
		}
	}
	if in.Type == domain.Postgres {
		// Selaras dengan dump.validate: libpq menganggap -d sebagai connection string penuh.
		db := strings.ToLower(in.Database)
		if strings.Contains(db, "=") || strings.IndexFunc(db, unicode.IsSpace) >= 0 ||
			strings.HasPrefix(db, "postgres:") || strings.HasPrefix(db, "postgresql:") {
			return bad("database_name must not look like a connection string")
		}
	}
	if hasControl(in.ToolDir) {
		return bad("tool_dir contains invalid characters")
	}
	if in.ToolDir != "" && !filepath.IsAbs(in.ToolDir) {
		return bad("tool_dir must be an absolute path")
	}
	if requirePassword && in.Password == "" {
		return bad("password is required")
	}
	if strings.ContainsAny(in.Password, "\x00\r\n") {
		return bad("password contains invalid characters")
	}
	if err := health.ValidateTLSMode(in.TLSMode); err != nil {
		return bad("tls_mode must be disable, require or verify-full")
	}
	if in.TLSMode == "" {
		in.TLSMode = "disable"
	}
	if in.HealthIntervalSeconds == 0 {
		in.HealthIntervalSeconds = 300
	}
	if in.HealthIntervalSeconds < 30 {
		return bad("health_interval_seconds must be at least 30")
	}
	return nil
}

const cols = `id, name, db_type, host, port, username, password_enc, database_name, tls_mode, tool_dir,
	health_enabled, health_interval_seconds, created_at, updated_at`

// scan membaca satu baris. Bila tolerant, kegagalan dekripsi tidak menggagalkan pemanggilan:
// Password dikosongkan dan PasswordUnreadable di-set.
func (s *Store) scan(row interface{ Scan(...any) error }, tolerant bool) (Connection, error) {
	var c Connection
	var typ, enc, created, updated string
	var he int
	if err := row.Scan(&c.ID, &c.Name, &typ, &c.Host, &c.Port, &c.Username, &enc, &c.Database, &c.TLSMode,
		&c.ToolDir, &he, &c.HealthIntervalSeconds, &created, &updated); err != nil {
		return Connection{}, err
	}
	c.Type = domain.DBType(typ)
	c.HealthEnabled = he == 1
	pw, err := s.box.Decrypt(enc)
	if err != nil {
		if !tolerant {
			return Connection{}, fmt.Errorf("connection %s: %w: %w", c.Name, ErrSecretsUnreadable, err)
		}
		c.PasswordUnreadable = true
	} else {
		c.Password = string(pw)
	}
	c.CreatedAt, _ = domain.ParseTime(created)
	c.UpdatedAt, _ = domain.ParseTime(updated)
	return c, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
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

// withWriteTx menjalankan fn dalam transaksi BEGIN IMMEDIATE.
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

func (s *Store) Create(ctx context.Context, in Input) (Connection, error) {
	if err := normalize(&in, true); err != nil {
		return Connection{}, err
	}
	enc, err := s.box.Encrypt([]byte(in.Password))
	if err != nil {
		return Connection{}, err
	}
	enabled := in.HealthEnabled == nil || *in.HealthEnabled
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO database_connections(id,name,db_type,host,port,username,password_enc,database_name,tls_mode,tool_dir,
		 health_enabled,health_interval_seconds,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, in.Name, string(in.Type), in.Host, in.Port, in.Username, enc, in.Database, in.TLSMode, in.ToolDir,
		boolInt(enabled), in.HealthIntervalSeconds, now, now)
	if isUnique(err) {
		return Connection{}, ErrNameTaken
	}
	if err != nil {
		return Connection{}, err
	}
	return s.Get(ctx, id)
}

// Get gagal dengan ErrSecretsUnreadable bila password tersimpan tidak terbaca.
// Duplicate membuat koneksi baru dari koneksi yang ada: semua pengaturan (host, port, user, password, TLS, health, ...)
// disalin di server, hanya nama dan nama database yang diganti. Password tidak pernah keluar dari server.
// Password sumber tidak terbaca → ErrSecretsUnreadable (perbaiki dulu lewat Edit).
func (s *Store) Duplicate(ctx context.Context, srcID, name, database string) (Connection, error) {
	src, err := s.Get(ctx, srcID)
	if err != nil {
		return Connection{}, err
	}
	enabled := src.HealthEnabled
	return s.Create(ctx, Input{Name: name, Type: src.Type, Host: src.Host, Port: src.Port, Username: src.Username,
		Password: src.Password, Database: database, TLSMode: src.TLSMode, ToolDir: src.ToolDir,
		HealthEnabled: &enabled, HealthIntervalSeconds: src.HealthIntervalSeconds})
}

func (s *Store) Get(ctx context.Context, id string) (Connection, error) { return s.get(ctx, id, false) }

// GetTolerant seperti Get, tetapi password yang tidak terbaca ditandai PasswordUnreadable (untuk UI/perbaikan).
func (s *Store) GetTolerant(ctx context.Context, id string) (Connection, error) {
	return s.get(ctx, id, true)
}

func (s *Store) get(ctx context.Context, id string, tolerant bool) (Connection, error) {
	c, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM database_connections WHERE id = ?`, id), tolerant)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotFound
	}
	return c, err
}

// List mengembalikan semua koneksi; yang passwordnya tidak terbaca tetap muncul dengan PasswordUnreadable.
func (s *Store) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM database_connections ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := s.scan(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Update: Password kosong mempertahankan password lama tanpa mendekripsinya, sehingga koneksi
// dengan password tak terbaca tetap bisa diedit; isi Password untuk memperbaikinya. Menghapus
// password tidak didukung. Berjalan dalam transaksi BEGIN IMMEDIATE.
//
// Semantik PUT (bukan PATCH): field yang kosong/nol direset ke default, bukan dipertahankan:
// tls_mode kosong -> "disable", health_interval_seconds 0 -> 300, tool_dir kosong -> "" (tanpa
// override), port 0 -> default tipe. Hanya password kosong dan health_enabled nil (keduanya
// dipertahankan) yang bersifat "tidak diubah".
func (s *Store) Update(ctx context.Context, id string, in Input) (Connection, error) {
	if err := normalize(&in, false); err != nil {
		return Connection{}, err
	}
	var newEnc string
	if in.Password != "" {
		var err error
		if newEnc, err = s.box.Encrypt([]byte(in.Password)); err != nil {
			return Connection{}, err
		}
	}
	err := s.withWriteTx(ctx, func(c *sql.Conn) error {
		var curEnabled int
		err := c.QueryRowContext(ctx, `SELECT health_enabled FROM database_connections WHERE id = ?`, id).Scan(&curEnabled)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		enabled := curEnabled == 1
		if in.HealthEnabled != nil {
			enabled = *in.HealthEnabled
		}
		_, err = c.ExecContext(ctx,
			`UPDATE database_connections SET name=?, db_type=?, host=?, port=?, username=?,
			 password_enc=CASE WHEN ? = '' THEN password_enc ELSE ? END, database_name=?,
			 tls_mode=?, tool_dir=?, health_enabled=?, health_interval_seconds=?, updated_at=? WHERE id=?`,
			in.Name, string(in.Type), in.Host, in.Port, in.Username, newEnc, newEnc, in.Database,
			in.TLSMode, in.ToolDir, boolInt(enabled), in.HealthIntervalSeconds, domain.FormatTime(s.now()), id)
		if isUnique(err) {
			return ErrNameTaken
		}
		return err
	})
	if err != nil {
		return Connection{}, err
	}
	return s.GetTolerant(ctx, id)
}

// Delete menghapus koneksi; pengecekan job dan DELETE atomik. Pelanggaran FK dipetakan ke
// InUseError tanpa daftar job.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.withWriteTx(ctx, func(c *sql.Conn) error {
		rows, err := c.QueryContext(ctx, `SELECT name FROM backup_jobs WHERE connection_id = ? ORDER BY name`, id)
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
		res, err := c.ExecContext(ctx, `DELETE FROM database_connections WHERE id = ?`, id)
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

// Target mengembalikan kredensial terdekripsi untuk dump/health (hanya di memori).
func (s *Store) Target(ctx context.Context, id string) (domain.DBTarget, error) {
	c, err := s.Get(ctx, id)
	if err != nil {
		return domain.DBTarget{}, err
	}
	return c.Target(), nil
}

// Store memenuhi health.Source (dipakai health.Monitor).
var _ health.Source = (*Store)(nil)

// ListMonitored mengembalikan koneksi dengan health check aktif; yang passwordnya tidak terbaca dilewati.
func (s *Store) ListMonitored(ctx context.Context) ([]Monitored, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Monitored
	for _, c := range all {
		if c.HealthEnabled && !c.PasswordUnreadable {
			out = append(out, Monitored{ID: c.ID, Name: c.Name, Target: c.Target(),
				Interval: time.Duration(c.HealthIntervalSeconds) * time.Second})
		}
	}
	return out, nil
}
