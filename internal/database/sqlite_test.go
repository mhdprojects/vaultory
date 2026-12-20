package database_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"vaultory/internal/database"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMigrateCreatesTablesAndIsIdempotent(t *testing.T) {
	db := open(t)
	for i := 0; i < 2; i++ {
		if err := database.Migrate(db); err != nil {
			t.Fatalf("migrate run %d: %v", i, err)
		}
	}
	want := []string{"users", "sessions", "settings", "database_connections", "health_checks",
		"storage_accounts", "backup_jobs", "backup_job_destinations", "backup_executions",
		"backup_artifacts", "execution_destinations", "backup_logs", "schema_migrations"}
	for _, name := range want {
		var n int
		err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("table %s missing (n=%d err=%v)", name, n, err)
		}
	}
	var v int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&v); err != nil || v != 2 {
		t.Errorf("schema_migrations rows = %d, err=%v", v, err)
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`INSERT INTO backup_job_destinations(job_id, account_id) VALUES('nope','nope')`)
	if err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestMultipleAccountsSameProvider(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?,?,?,?)`
	for i, name := range []string{"gdrive-1", "gdrive-2", "ftp-nas", "ftp-vps"} {
		prov := "gdrive"
		if name[0] == 'f' {
			prov = "ftp"
		}
		if _, err := db.Exec(ins, string(rune('a'+i)), name, prov, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
	}
	if _, err := db.Exec(ins, "z", "gdrive-1", "gdrive", "x", "x"); err == nil {
		t.Fatal("duplicate account name must be rejected")
	}
}

func TestJobTypeConstraint(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`INSERT INTO backup_jobs(id,name,job_type,created_at,updated_at) VALUES('1','j','database','x','x')`)
	if err == nil {
		t.Fatal("database job without connection_id must be rejected")
	}
}
