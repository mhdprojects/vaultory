package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"vaultory/internal/domain"
)

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in           string
		major, minor int
		patch        int
		flavor       Flavor
	}{
		{"pg_dump (PostgreSQL) 16.2", 16, 2, -1, FlavorPostgres},
		{"pg_dump (PostgreSQL) 17.0 (Debian 17.0-1.pgdg120+1)", 17, 0, -1, FlavorPostgres},
		{"mysqldump  Ver 8.0.36 for Linux on x86_64 (MySQL Community Server - GPL)", 8, 0, 36, ""},
		{"mysqldump  Ver 10.19 Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)", 10, 19, -1, FlavorMariaDB},
		{"mariadb-dump from 11.4.2-MariaDB, client 10.19 for Linux (x86_64)", 11, 4, 2, FlavorMariaDB},
		{"16.2 (Debian 16.2-1.pgdg120+2)", 16, 2, -1, ""},
		{"10.11.6-MariaDB-0+deb12u1", 10, 11, 6, FlavorMariaDB},
	}
	for _, c := range cases {
		v, err := ParseVersion(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if v.Major != c.major || v.Minor != c.minor || v.Patch != c.patch || v.Flavor != c.flavor {
			t.Errorf("%q => %+v", c.in, v)
		}
	}
	if _, err := ParseVersion("no version here"); err == nil {
		t.Error("expected error for text without version")
	}
}

func TestVersionString(t *testing.T) {
	if s := (Version{Major: 16, Minor: 2, Patch: -1}).String(); s != "16.2" {
		t.Errorf("got %q", s)
	}
	if s := (Version{Major: 8, Minor: 0, Patch: 36}).String(); s != "8.0.36" {
		t.Errorf("got %q", s)
	}
}

func TestDumpTool(t *testing.T) {
	if DumpTool(domain.Postgres) != "pg_dump" || DumpTool(domain.MySQL) != "mysqldump" || DumpTool(domain.MariaDB) != "mariadb-dump" {
		t.Fatal("wrong tool names")
	}
}

func TestResolveFromDir(t *testing.T) {
	dir := t.TempDir()
	file := "pg_dump"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	full := filepath.Join(dir, file)
	if err := os.WriteFile(full, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(dir, "pg_dump")
	if err != nil || got != full {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := Resolve(dir, "mysqldump"); err == nil {
		t.Fatal("missing tool in dir must error")
	}
	if _, err := Resolve("", "vaultory-no-such-tool-xyz"); err == nil {
		t.Fatal("missing tool in PATH must error")
	}
}
