package connections

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"vaultory/internal/domain"
)

func absToolDir() string {
	if runtime.GOOS == "windows" {
		return `C:\tools\pg`
	}
	return "/opt/pg/bin"
}

func TestToolDirMustBeAbsolute(t *testing.T) {
	in := pgInput("x")
	in.ToolDir = "relative/dir"
	if _, err := Normalize(in, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("relative tool_dir: %v", err)
	}
	in.ToolDir = absToolDir()
	if out, err := Normalize(in, true); err != nil || out.ToolDir != in.ToolDir {
		t.Fatalf("absolute tool_dir: %+v %v", out, err)
	}
	in.ToolDir = ""
	if _, err := Normalize(in, true); err != nil {
		t.Fatalf("empty tool_dir must be allowed: %v", err)
	}
}

func TestNormalizeDoesNotMutateInput(t *testing.T) {
	in := Input{Name: "  spaced  ", Type: domain.MySQL, Host: "h", Username: "u", Password: "p", Database: "d"}
	orig := in
	out, err := Normalize(in, true)
	if err != nil {
		t.Fatal(err)
	}
	if in != orig {
		t.Fatalf("input mutated: %+v", in)
	}
	if out.Name != "spaced" || out.Port != 3306 || out.TLSMode != "disable" || out.HealthIntervalSeconds != 300 {
		t.Fatalf("defaults/trim: %+v", out)
	}
	pg := Input{Name: "n", Type: domain.Postgres, Host: "h", Username: "u", Password: "p", Database: "d"}
	if o, _ := Normalize(pg, true); o.Port != 5432 {
		t.Fatalf("pg port %d", o.Port)
	}
	for name, m := range map[string]func(*Input){
		"hostile host": func(i *Input) { i.Host = "-oProxy" },
		"hostile db":   func(i *Input) { i.Database = "host=x" },
		"no password":  func(i *Input) { i.Password = "" },
	} {
		bad := pg
		m(&bad)
		_, err := Normalize(bad, true)
		var v *ValidationError
		if !errors.As(err, &v) || !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	nopw := pg
	nopw.Password = ""
	if _, err := Normalize(nopw, false); err != nil {
		t.Fatalf("requirePassword=false: %v", err)
	}
}

func rawEnc(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var enc string
	if err := db.QueryRow(`SELECT password_enc FROM database_connections WHERE id=?`, id).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	return enc
}

// Update memakai semantik PUT: field kosong direset ke default.
func TestUpdateResetsOmittedFieldsToDefaults(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	in := pgInput("a")
	in.TLSMode = "require"
	in.HealthIntervalSeconds = 600
	in.ToolDir = absToolDir()
	c, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if c.TLSMode != "require" || c.HealthIntervalSeconds != 600 || c.ToolDir != in.ToolDir {
		t.Fatalf("create: %+v", c)
	}
	put := pgInput("a")
	put.Password = ""
	u, err := s.Update(ctx, c.ID, put)
	if err != nil {
		t.Fatal(err)
	}
	if u.TLSMode != "disable" || u.HealthIntervalSeconds != 300 || u.ToolDir != "" {
		t.Fatalf("PUT must reset omitted fields: %+v", u)
	}
}

func TestUpdateEmptyPasswordKeepsCiphertextIdentical(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	before := rawEnc(t, db, c.ID)
	in := pgInput("a")
	in.Password = ""
	in.Host = "h2"
	if _, err := s.Update(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	if after := rawEnc(t, db, c.ID); after != before {
		t.Fatalf("ciphertext changed: %q -> %q", before, after)
	}
	in.Password = "changed"
	if _, err := s.Update(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	if rawEnc(t, db, c.ID) == before {
		t.Fatal("ciphertext must change with new password")
	}
}

func TestSamePasswordDifferentCiphertexts(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, pgInput("a"))
	b, _ := s.Create(ctx, pgInput("b"))
	if rawEnc(t, db, a.ID) == rawEnc(t, db, b.ID) {
		t.Fatal("identical ciphertexts for same password (nonce reuse?)")
	}
}

func TestNoPlaintextPasswordInAnyColumn(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	in := pgInput("a")
	in.Password = "Zq9-plaintext-canary"
	c, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	scanAll := func(stage string) {
		rows, err := db.Query(`SELECT * FROM database_connections`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		n := 0
		for rows.Next() {
			n++
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if strings.Contains(fmt.Sprint(v), "plaintext-canary") {
					t.Fatalf("%s: plaintext password in column %s", stage, cols[i])
				}
			}
		}
		if n != 1 {
			t.Fatalf("%s: rows = %d", stage, n)
		}
	}
	scanAll("create")
	in.Password = "Zq9-plaintext-canary-2"
	if _, err := s.Update(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	scanAll("update")
}

func TestUpdateHealthEnabledToggle(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	if !c.HealthEnabled {
		t.Fatal("default must be enabled")
	}
	in := pgInput("a")
	in.Password = ""
	f, tr := false, true
	in.HealthEnabled = &f
	if u, _ := s.Update(ctx, c.ID, in); u.HealthEnabled {
		t.Fatal("want disabled")
	}
	in.HealthEnabled = nil // tidak diubah
	if u, _ := s.Update(ctx, c.ID, in); u.HealthEnabled {
		t.Fatal("nil must keep disabled")
	}
	in.HealthEnabled = &tr
	if u, _ := s.Update(ctx, c.ID, in); !u.HealthEnabled {
		t.Fatal("want enabled")
	}
}

func TestPasswordSetFalseForEmptyStoredPassword(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	empty, err := s.box.Encrypt(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE database_connections SET password_enc=?`, empty); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Public(); p.PasswordSet || p.PasswordUnreadable {
		t.Fatalf("public: %+v", p)
	}
}

func TestIsForeignKeyAndIsUnique(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	_, uniqErr := db.Exec(`INSERT INTO database_connections(id,name,db_type,host,port,username,password_enc,database_name,tls_mode,tool_dir,health_enabled,health_interval_seconds,created_at,updated_at)
		SELECT 'other',name,db_type,host,port,username,password_enc,database_name,tls_mode,tool_dir,health_enabled,health_interval_seconds,created_at,updated_at FROM database_connections WHERE id=?`, c.ID)
	if !isUnique(uniqErr) || isForeignKey(uniqErr) {
		t.Fatalf("unique err misclassified: %v", uniqErr)
	}
	_, fkErr := db.Exec(`INSERT INTO backup_jobs(id,name,job_type,connection_id,created_at,updated_at) VALUES('j','J','database','no-such-conn','x','x')`)
	if !isForeignKey(fkErr) || isUnique(fkErr) {
		t.Fatalf("fk err misclassified: %v", fkErr)
	}
	if isUnique(nil) || isForeignKey(nil) || isUnique(errors.New("x")) || isForeignKey(errors.New("x")) {
		t.Fatal("false positives")
	}
	// FK pada DELETE dipetakan ke InUseError kosong dengan pesan generik.
	e := &InUseError{}
	if e.Error() != "connection is still referenced by other records" || UserMessage(e) != e.Error() {
		t.Fatalf("empty InUseError message: %q", e.Error())
	}
	_ = s
}
