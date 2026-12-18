// Package health memeriksa kesiapan sebuah koneksi database untuk di-backup.
package health

import (
	"context"
	"fmt"
	"strings"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

type Deps struct {
	Resolve     func(dir, name string) (string, error)
	ToolVersion func(ctx context.Context, path string) (tools.Version, error)
	// Ping membuka koneksi, menjalankan query versi, dan mengembalikan versi server + latensi.
	Ping func(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error)
}

func DefaultDeps() Deps {
	return Deps{Resolve: tools.Resolve, ToolVersion: tools.DetectVersion, Ping: realPing}
}

type Checker struct{ deps Deps }

func NewChecker(d Deps) *Checker { return &Checker{deps: d} }

func redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "***")
}

// Check berurutan: utilitas native → koneksi+autentikasi (latensi, versi server) → kompatibilitas versi.
func (c *Checker) Check(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	name := tools.DumpTool(t.Type)
	path, err := c.deps.Resolve(t.ToolDir, name)
	if err != nil {
		return domain.HealthResult{Status: domain.Unhealthy,
			Message: fmt.Sprintf("%s not found: set the tool directory or add it to PATH", name)}
	}
	tv, err := c.deps.ToolVersion(ctx, path)
	if err != nil {
		return domain.HealthResult{Status: domain.Unhealthy,
			Message: fmt.Sprintf("cannot run %s: %s", name, redact(err.Error(), t.Password))}
	}
	res := domain.HealthResult{ToolVersion: tv.String()}

	sv, latency, err := c.deps.Ping(ctx, t)
	if err != nil {
		res.Status = domain.Unhealthy
		res.Message = "cannot connect: " + redact(err.Error(), t.Password)
		return res
	}
	res.LatencyMS = latency.Milliseconds()
	res.ServerVersion = sv.String()

	if ok, msg := Compatible(t.Type, tv, sv); !ok {
		res.Status = domain.Degraded
		res.Message = msg
		return res
	}
	res.Status = domain.Healthy
	res.Message = "OK"
	return res
}

// Compatible memeriksa apakah utilitas dump cocok dengan server.
func Compatible(t domain.DBType, tool, server tools.Version) (bool, string) {
	switch t {
	case domain.Postgres:
		if tool.Major < server.Major {
			return false, fmt.Sprintf("pg_dump %d is older than server %d; install pg_dump %d or newer", tool.Major, server.Major, server.Major)
		}
	case domain.MySQL:
		if server.Flavor == tools.FlavorMariaDB {
			return false, "server is MariaDB; create this connection as type mariadb and use mariadb-dump"
		}
		if tool.Flavor == tools.FlavorMariaDB {
			return false, "the mysqldump found is the MariaDB client; install the MySQL client tools or set the tool directory"
		}
		if tool.Major < server.Major {
			return false, fmt.Sprintf("mysqldump %s is older than server %s; use a mysqldump of the same major version or newer", tool, server)
		}
	case domain.MariaDB:
		if server.Flavor == tools.FlavorMySQL {
			return false, "server is MySQL; create this connection as type mysql and use mysqldump"
		}
	}
	return true, ""
}
