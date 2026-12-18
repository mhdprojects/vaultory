package dump

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"vaultory/internal/domain"
)

func target(t domain.DBType) domain.DBTarget {
	return domain.DBTarget{Type: t, Host: "db.local", Port: 5432, User: "backup", Password: "s3cret", Database: "appdb"}
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return strings.TrimPrefix(e, key+"=")
		}
	}
	return ""
}

func TestPostgresPlan(t *testing.T) {
	plan, err := Build(target(domain.Postgres), "/usr/bin/pg_dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-h", "db.local", "-p", "5432", "-U", "backup", "-d", "appdb", "-Fc", "--no-password"}
	if strings.Join(plan.Spec.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v", plan.Spec.Args)
	}
	if plan.Spec.Path != "/usr/bin/pg_dump" || plan.EntryName != "appdb.dump" {
		t.Fatalf("path/entry wrong: %s %s", plan.Spec.Path, plan.EntryName)
	}
	for _, a := range plan.Spec.Args {
		if strings.Contains(a, "s3cret") {
			t.Fatal("password must never appear in args")
		}
	}
	passfile := envValue(plan.Spec.Env, "PGPASSFILE")
	data, err := os.ReadFile(passfile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "db.local:5432:appdb:backup:s3cret\n" {
		t.Fatalf("pgpass content = %q", data)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(passfile); st.Mode().Perm() != 0o600 {
			t.Fatalf("pgpass perms = %v", st.Mode().Perm())
		}
	}
	if envValue(plan.Spec.Env, "PGSSLMODE") != "disable" {
		t.Fatalf("sslmode = %q", envValue(plan.Spec.Env, "PGSSLMODE"))
	}
	if len(plan.Spec.Redact) != 1 || plan.Spec.Redact[0] != "s3cret" {
		t.Fatalf("redact = %v", plan.Spec.Redact)
	}
	plan.Cleanup()
	if _, err := os.Stat(passfile); err == nil {
		t.Fatal("cleanup must remove the credential file")
	}
}

func TestPostgresPassfileEscaping(t *testing.T) {
	tg := target(domain.Postgres)
	tg.Password = `a:b\c`
	plan, err := Build(tg, "pg_dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	data, _ := os.ReadFile(envValue(plan.Spec.Env, "PGPASSFILE"))
	if string(data) != `db.local:5432:appdb:backup:a\:b\\c`+"\n" {
		t.Fatalf("escaping wrong: %q", data)
	}
}

func TestPostgresTLSModes(t *testing.T) {
	for in, want := range map[string]string{"": "disable", "disable": "disable", "require": "require", "verify-full": "verify-full"} {
		tg := target(domain.Postgres)
		tg.TLSMode = in
		plan, err := Build(tg, "pg_dump", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got := envValue(plan.Spec.Env, "PGSSLMODE"); got != want {
			t.Errorf("tls %q => %q, want %q", in, got, want)
		}
		plan.Cleanup()
	}
}

func TestMySQLPlan(t *testing.T) {
	tg := target(domain.MySQL)
	tg.Port = 3306
	plan, err := Build(tg, "/usr/bin/mysqldump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	args := plan.Spec.Args
	if !strings.HasPrefix(args[0], "--defaults-extra-file=") {
		t.Fatalf("defaults-extra-file must be first arg: %v", args)
	}
	for _, must := range []string{"--host=db.local", "--port=3306", "--user=backup", "--ssl-mode=DISABLED",
		"--single-transaction", "--routines", "--triggers", "--events"} {
		if !contains(args, must) {
			t.Errorf("missing arg %s in %v", must, args)
		}
	}
	if args[len(args)-1] != "appdb" {
		t.Fatalf("database must be last arg: %v", args)
	}
	for _, a := range args {
		if strings.Contains(a, "s3cret") {
			t.Fatal("password in args")
		}
	}
	file := strings.TrimPrefix(args[0], "--defaults-extra-file=")
	data, _ := os.ReadFile(file)
	if string(data) != "[client]\npassword=\"s3cret\"\n" {
		t.Fatalf("option file = %q", data)
	}
	if plan.EntryName != "appdb.sql" {
		t.Fatalf("entry = %s", plan.EntryName)
	}
}

func TestMariaDBPlanTLS(t *testing.T) {
	tg := target(domain.MariaDB)
	tg.Port = 3306
	tg.TLSMode = "verify-full"
	plan, err := Build(tg, "/usr/bin/mariadb-dump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	if !contains(plan.Spec.Args, "--ssl") || !contains(plan.Spec.Args, "--ssl-verify-server-cert") {
		t.Fatalf("verify-full flags missing: %v", plan.Spec.Args)
	}
	tg.TLSMode = "disable"
	plan2, _ := Build(tg, "mariadb-dump", t.TempDir())
	defer plan2.Cleanup()
	if !contains(plan2.Spec.Args, "--skip-ssl") {
		t.Fatalf("disable must use --skip-ssl: %v", plan2.Spec.Args)
	}
}

func TestMySQLOptionFileEscaping(t *testing.T) {
	tg := target(domain.MySQL)
	tg.Port = 3306
	tg.Password = `pa"ss\w`
	plan, err := Build(tg, "mysqldump", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Cleanup()
	file := strings.TrimPrefix(plan.Spec.Args[0], "--defaults-extra-file=")
	data, _ := os.ReadFile(file)
	if string(data) != "[client]\npassword=\"pa\\\"ss\\\\w\"\n" {
		t.Fatalf("escaping wrong: %q", data)
	}
}

func TestValidationRejectsUnsafeValues(t *testing.T) {
	mut := []func(*domain.DBTarget){
		func(d *domain.DBTarget) { d.Host = "" },
		func(d *domain.DBTarget) { d.Host = "-evil" },
		func(d *domain.DBTarget) { d.User = "--user" },
		func(d *domain.DBTarget) { d.Database = "-x" },
		func(d *domain.DBTarget) { d.Database = "" },
		func(d *domain.DBTarget) { d.Port = 0 },
		func(d *domain.DBTarget) { d.Port = 70000 },
		func(d *domain.DBTarget) { d.Password = "line1\nline2" },
		func(d *domain.DBTarget) { d.TLSMode = "bogus" },
		func(d *domain.DBTarget) { d.Type = "oracle" },
	}
	for i, m := range mut {
		tg := target(domain.Postgres)
		m(&tg)
		if _, err := Build(tg, "pg_dump", t.TempDir()); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
