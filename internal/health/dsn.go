package health

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

// connectTimeout adalah satu-satunya batas waktu koneksi/ping (dipakai Check, connect_timeout, dan timeout MySQL).
const connectTimeout = 10 * time.Second

// ValidateTLSMode menerima himpunan mode yang sama dengan dump.validate.
func ValidateTLSMode(mode string) error {
	switch mode {
	case "", "disable", "require", "verify-full":
		return nil
	}
	return fmt.Errorf("unsupported tls mode %q", mode)
}

// dialHost membuang kurung siku IPv6 agar JoinHostPort tidak menggandakannya.
func dialHost(h string) string {
	return strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
}

func sslMode(mode string) string {
	if mode == "" {
		return "disable"
	}
	return mode
}

// PostgresDSN membangun URL koneksi dengan kredensial ter-escape.
func PostgresDSN(t domain.DBTarget) string {
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(t.User, t.Password),
		Host:   net.JoinHostPort(dialHost(t.Host), strconv.Itoa(t.Port)),
		Path:   "/" + t.Database,
	}
	q := url.Values{}
	q.Set("sslmode", sslMode(t.TLSMode))
	q.Set("connect_timeout", strconv.Itoa(int(connectTimeout.Seconds())))
	u.RawQuery = q.Encode()
	return u.String()
}

// MySQLDSN dipakai untuk MySQL maupun MariaDB.
func MySQLDSN(t domain.DBTarget) string {
	cfg := mysql.NewConfig()
	cfg.User = t.User
	cfg.Passwd = t.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(dialHost(t.Host), strconv.Itoa(t.Port))
	cfg.DBName = t.Database
	cfg.Timeout = connectTimeout
	cfg.ReadTimeout = connectTimeout
	switch t.TLSMode {
	case "require":
		cfg.TLSConfig = "skip-verify"
	case "verify-full":
		cfg.TLSConfig = "true"
	case "", "disable":
		cfg.TLSConfig = "false"
	default: // gagal tertutup; mode tak dikenal ditolak oleh ValidateTLSMode
		cfg.TLSConfig = "true"
	}
	return cfg.FormatDSN()
}

// serverVersion mem-parse versi server dan menetapkan flavor. Untuk MySQL/MariaDB, MariaDB bila
// versi atau version_comment menyebut "mariadb" (tanpa membedakan huruf besar/kecil); selain itu MySQL.
func serverVersion(typ domain.DBType, raw, comment string) (tools.Version, error) {
	v, err := tools.ParseVersion(raw)
	if err != nil {
		return tools.Version{}, err
	}
	if typ == domain.Postgres {
		v.Flavor = tools.FlavorPostgres
		return v, nil
	}
	if strings.Contains(strings.ToLower(raw+" "+comment), "mariadb") {
		v.Flavor = tools.FlavorMariaDB
	} else {
		v.Flavor = tools.FlavorMySQL
	}
	return v, nil
}

// realPing membuka koneksi, menjalankan query versi server, dan mengukur waktu total (koneksi + query).
func realPing(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error) {
	if err := ValidateTLSMode(t.TLSMode); err != nil {
		return tools.Version{}, 0, err
	}
	var driver, dsn, query string
	switch t.Type {
	case domain.Postgres:
		driver, dsn, query = "pgx", PostgresDSN(t), "SHOW server_version"
	default:
		driver, dsn, query = "mysql", MySQLDSN(t), "SELECT VERSION(), @@version_comment"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return tools.Version{}, 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	start := time.Now()
	var raw, comment string
	row := db.QueryRowContext(ctx, query)
	if t.Type == domain.Postgres {
		err = row.Scan(&raw)
	} else {
		var c sql.NullString
		err = row.Scan(&raw, &c)
		comment = c.String
	}
	if err != nil {
		return tools.Version{}, 0, err
	}
	latency := time.Since(start)

	v, err := serverVersion(t.Type, raw, comment)
	if err != nil {
		return tools.Version{}, latency, err
	}
	return v, latency, nil
}
