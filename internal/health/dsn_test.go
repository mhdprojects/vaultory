package health

import (
	"net/url"
	"testing"

	"github.com/go-sql-driver/mysql"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

func TestPostgresDSNEscapesCredentials(t *testing.T) {
	tg := domain.DBTarget{Type: domain.Postgres, Host: "db.local", Port: 5432, User: "us@er", Password: "p@ss:w/rd#?%", Database: "app db", TLSMode: "require"}
	dsn := PostgresDSN(tg)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.User.Username() != "us@er" || pw != "p@ss:w/rd#?%" {
		t.Fatalf("credentials mangled: %q / %q", u.User.Username(), pw)
	}
	if u.Host != "db.local:5432" || u.Path != "/app db" {
		t.Fatalf("host/path wrong: %s %s", u.Host, u.Path)
	}
	if u.Query().Get("sslmode") != "require" || u.Query().Get("connect_timeout") != "10" {
		t.Fatalf("query wrong: %s", u.RawQuery)
	}
}

func TestPostgresDSNDefaultsToSSLDisable(t *testing.T) {
	dsn := PostgresDSN(domain.DBTarget{Host: "h", Port: 1, User: "u", Database: "d"})
	u, _ := url.Parse(dsn)
	if u.Query().Get("sslmode") != "disable" {
		t.Fatalf("sslmode = %q", u.Query().Get("sslmode"))
	}
}

func TestMySQLDSN(t *testing.T) {
	tg := domain.DBTarget{Type: domain.MySQL, Host: "db.local", Port: 3306, User: "u", Password: "p@ss/word", Database: "app", TLSMode: "verify-full"}
	cfg, err := mysql.ParseDSN(MySQLDSN(tg))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "u" || cfg.Passwd != "p@ss/word" || cfg.Addr != "db.local:3306" || cfg.DBName != "app" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Timeout.Seconds() != 10 {
		t.Fatalf("timeout = %v", cfg.Timeout)
	}
}

func TestServerVersionFlavor(t *testing.T) {
	cases := []struct {
		name    string
		typ     domain.DBType
		raw     string
		comment string
		want    tools.Flavor
		major   int
	}{
		{"pg", domain.Postgres, "16.2 (Debian 16.2-1)", "", tools.FlavorPostgres, 16},
		{"plain mysql", domain.MySQL, "8.0.36", "MySQL Community Server - GPL", tools.FlavorMySQL, 8},
		{"plain version no comment", domain.MySQL, "8.0.36", "", tools.FlavorMySQL, 8},
		{"mariadb in version", domain.MySQL, "10.11.6-MariaDB-1:10.11.6+maria~ubu2204", "", tools.FlavorMariaDB, 10},
		{"mariadb in comment only", domain.MariaDB, "10.11.6", "mariadb.org binary distribution", tools.FlavorMariaDB, 10},
		{"mariadb type plain version", domain.MariaDB, "11.4.2", "", tools.FlavorMySQL, 11},
		{"mariadb mixed case", domain.MySQL, "10.5.8-MARIADB", "", tools.FlavorMariaDB, 10},
	}
	for _, c := range cases {
		v, err := serverVersion(c.typ, c.raw, c.comment)
		if err != nil || v.Flavor != c.want || v.Major != c.major {
			t.Errorf("%s: %+v err=%v", c.name, v, err)
		}
	}
	if _, err := serverVersion(domain.MySQL, "garbage", ""); err == nil {
		t.Error("expected parse error")
	}
}
