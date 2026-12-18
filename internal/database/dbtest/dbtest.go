// Package dbtest menyediakan SQLite sementara yang sudah termigrasi untuk test.
package dbtest

import (
	"database/sql"
	"path/filepath"
	"testing"

	"vaultory/internal/database"
)

func New(t testing.TB) *sql.DB {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	return db
}
