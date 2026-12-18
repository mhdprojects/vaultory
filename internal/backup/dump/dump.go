// Package dump membangun spesifikasi proses untuk utilitas dump native. Paket ini tidak menjalankan apa pun.
package dump

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"

	"vaultory/internal/backup/process"
	"vaultory/internal/domain"
)

type Plan struct {
	Spec      process.Spec
	EntryName string // nama entry di dalam ZIP
	Cleanup   func() // menghapus file kredensial sementara; selalu non-nil
}

// Build memvalidasi target lalu membuat Plan. toolPath adalah executable yang sudah di-resolve;
// tmpDir adalah folder untuk file kredensial sementara ("" = default OS).
func Build(t domain.DBTarget, toolPath, tmpDir string) (Plan, error) {
	if err := validate(&t); err != nil {
		return Plan{}, err
	}
	switch t.Type {
	case domain.Postgres:
		return buildPostgres(t, toolPath, tmpDir)
	case domain.MySQL:
		return buildMySQL(t, toolPath, tmpDir, false)
	case domain.MariaDB:
		return buildMySQL(t, toolPath, tmpDir, true)
	}
	return Plan{}, fmt.Errorf("unsupported database type %q", t.Type)
}

func validate(t *domain.DBTarget) error {
	if !t.Type.Valid() {
		return fmt.Errorf("unsupported database type %q", t.Type)
	}
	fields := []struct{ name, value string }{{"host", t.Host}, {"user", t.User}, {"database", t.Database}}
	for _, f := range fields {
		name, v := f.name, f.value
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
		if strings.HasPrefix(v, "-") {
			return fmt.Errorf("%s must not start with '-'", name)
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("%s contains invalid characters", name)
		}
	}
	if t.Type == domain.Postgres {
		// libpq memperlakukan nilai -d sebagai connection string penuh bila mengandung '=' atau berawalan URI.
		db := strings.ToLower(t.Database)
		if strings.Contains(db, "=") || strings.IndexFunc(db, unicode.IsSpace) >= 0 ||
			strings.HasPrefix(db, "postgres:") || strings.HasPrefix(db, "postgresql:") {
			return errors.New("database must not look like a connection string (no '=', whitespace, or postgres: URI prefix)")
		}
	}
	if strings.ContainsAny(t.Password, "\x00\r\n") {
		return errors.New("password contains characters that cannot be passed safely (NUL or newline)")
	}
	if t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("port %d out of range", t.Port)
	}
	switch t.TLSMode {
	case "":
		t.TLSMode = "disable"
	case "disable", "require", "verify-full":
	default:
		return fmt.Errorf("unknown tls mode %q", t.TLSMode)
	}
	return nil
}

func writeSecretFile(dir, pattern, content string) (string, func(), error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", nil, fmt.Errorf("create credential file: %w", err)
	}
	name := f.Name()
	cleanup := func() { os.Remove(name) }
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		cleanup()
		return "", nil, err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return name, cleanup, nil
}

func escapePgpass(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `:`, `\:`)
}

func buildPostgres(t domain.DBTarget, toolPath, tmpDir string) (Plan, error) {
	line := strings.Join([]string{escapePgpass(t.Host), strconv.Itoa(t.Port), escapePgpass(t.Database),
		escapePgpass(t.User), escapePgpass(t.Password)}, ":") + "\n"
	file, cleanup, err := writeSecretFile(tmpDir, "vaultory-pgpass-*", line)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		Spec: process.Spec{
			Path: toolPath,
			Args: []string{"-h", t.Host, "-p", strconv.Itoa(t.Port), "-U", t.User, "-d", t.Database, "-Fc", "--no-password"},
			Env: []string{
				"PGPASSFILE=" + file,
				"PGSSLMODE=" + t.TLSMode,
				"PGCONNECT_TIMEOUT=15",
			},
			Redact: []string{t.Password},
		},
		EntryName: t.Database + ".dump",
		Cleanup:   cleanup,
	}, nil
}

func escapeOptValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func buildMySQL(t domain.DBTarget, toolPath, tmpDir string, mariadb bool) (Plan, error) {
	file, cleanup, err := writeSecretFile(tmpDir, "vaultory-mycnf-*", "[client]\npassword=\""+escapeOptValue(t.Password)+"\"\n")
	if err != nil {
		return Plan{}, err
	}
	args := []string{
		"--defaults-extra-file=" + file, // harus argumen pertama
		"--host=" + t.Host,
		"--port=" + strconv.Itoa(t.Port),
		"--user=" + t.User,
	}
	args = append(args, tlsArgs(t.TLSMode, mariadb)...)
	args = append(args, "--single-transaction", "--routines", "--triggers", "--events")
	if !mariadb {
		args = append(args, "--no-tablespaces") // MySQL 8: tanpa hak PROCESS; mariadb-dump menolak opsi ini
	}
	args = append(args, t.Database)
	return Plan{
		Spec:      process.Spec{Path: toolPath, Args: args, Redact: []string{t.Password}},
		EntryName: t.Database + ".sql",
		Cleanup:   cleanup,
	}, nil
}

func tlsArgs(mode string, mariadb bool) []string {
	if mariadb {
		switch mode {
		case "require":
			return []string{"--ssl"}
		case "verify-full":
			return []string{"--ssl", "--ssl-verify-server-cert"}
		}
		return []string{"--skip-ssl"}
	}
	switch mode {
	case "require":
		return []string{"--ssl-mode=REQUIRED"}
	case "verify-full":
		return []string{"--ssl-mode=VERIFY_IDENTITY"}
	}
	return []string{"--ssl-mode=DISABLED"}
}
