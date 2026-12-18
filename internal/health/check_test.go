package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

func v(major, minor int, flavor tools.Flavor) tools.Version {
	return tools.Version{Major: major, Minor: minor, Patch: -1, Flavor: flavor}
}

func TestCompatible(t *testing.T) {
	cases := []struct {
		name         string
		typ          domain.DBType
		tool, server tools.Version
		ok           bool
		contains     string
	}{
		{"pg same", domain.Postgres, v(16, 2, ""), v(16, 1, ""), true, ""},
		{"pg newer tool", domain.Postgres, v(17, 0, ""), v(15, 4, ""), true, ""},
		{"pg older tool", domain.Postgres, v(14, 0, ""), v(16, 2, ""), false, "older"},
		{"mysql ok", domain.MySQL, v(8, 0, ""), v(8, 0, tools.FlavorMySQL), true, ""},
		{"mysql tool older", domain.MySQL, v(5, 7, ""), v(8, 0, tools.FlavorMySQL), false, "older"},
		{"mysql type vs mariadb server", domain.MySQL, v(8, 0, ""), v(10, 11, tools.FlavorMariaDB), false, "MariaDB"},
		{"mysql type with mariadb client", domain.MySQL, v(10, 19, tools.FlavorMariaDB), v(8, 0, tools.FlavorMySQL), false, "MariaDB"},
		{"mariadb ok", domain.MariaDB, v(11, 4, tools.FlavorMariaDB), v(10, 11, tools.FlavorMariaDB), true, ""},
		{"mariadb type vs mysql server", domain.MariaDB, v(11, 4, tools.FlavorMariaDB), v(8, 0, tools.FlavorMySQL), false, "MySQL"},
	}
	for _, c := range cases {
		ok, msg := Compatible(c.typ, c.tool, c.server)
		if ok != c.ok || (c.contains != "" && !strings.Contains(msg, c.contains)) {
			t.Errorf("%s: ok=%v msg=%q", c.name, ok, msg)
		}
	}
}

type deps struct {
	resolveErr error
	toolVer    tools.Version
	toolErr    error
	serverVer  tools.Version
	latency    time.Duration
	pingErr    error
}

func (d deps) toDeps() Deps {
	return Deps{
		Resolve: func(dir, name string) (string, error) {
			if d.resolveErr != nil {
				return "", d.resolveErr
			}
			return "/fake/" + name, nil
		},
		ToolVersion: func(ctx context.Context, path string) (tools.Version, error) { return d.toolVer, d.toolErr },
		Ping: func(ctx context.Context, tg domain.DBTarget) (tools.Version, time.Duration, error) {
			return d.serverVer, d.latency, d.pingErr
		},
	}
}

func target() domain.DBTarget {
	return domain.DBTarget{Type: domain.Postgres, Host: "h", Port: 5432, User: "u", Password: "topsecret", Database: "d"}
}

func TestCheckHealthy(t *testing.T) {
	c := NewChecker(deps{toolVer: v(16, 2, ""), serverVer: v(16, 1, ""), latency: 42 * time.Millisecond}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Healthy || r.LatencyMS != 42 || r.ToolVersion != "16.2" || r.ServerVersion != "16.1" {
		t.Fatalf("%+v", r)
	}
}

func TestCheckToolMissingIsUnhealthy(t *testing.T) {
	c := NewChecker(deps{resolveErr: errors.New("pg_dump not found in PATH")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy || !strings.Contains(r.Message, "pg_dump") {
		t.Fatalf("%+v", r)
	}
}

func TestCheckToolVersionFailure(t *testing.T) {
	c := NewChecker(deps{toolErr: errors.New("exec format error")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy {
		t.Fatalf("%+v", r)
	}
}

func TestCheckConnectionFailureRedactsPassword(t *testing.T) {
	c := NewChecker(deps{toolVer: v(16, 2, ""), pingErr: errors.New("auth failed for password topsecret")}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Unhealthy || strings.Contains(r.Message, "topsecret") {
		t.Fatalf("%+v", r)
	}
	if r.ToolVersion != "16.2" {
		t.Fatalf("tool version should still be reported: %+v", r)
	}
}

func TestCheckIncompatibleIsDegraded(t *testing.T) {
	c := NewChecker(deps{toolVer: v(14, 0, ""), serverVer: v(16, 2, ""), latency: time.Millisecond}.toDeps())
	r := c.Check(context.Background(), target())
	if r.Status != domain.Degraded || !strings.Contains(r.Message, "older") {
		t.Fatalf("%+v", r)
	}
	if r.ServerVersion != "16.2" {
		t.Fatalf("%+v", r)
	}
}
