package connections

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/secret"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{3}, 32))
	return NewStore(db, box), db
}

func pgInput(name string) Input {
	return Input{Name: name, Type: domain.Postgres, Host: "db.local", Username: "backup", Password: "s3cret", Database: "appdb"}
}

func TestCreateAppliesDefaultsAndEncryptsPassword(t *testing.T) {
	s, db := newStore(t)
	c, err := s.Create(context.Background(), pgInput("prod-pg"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 5432 || c.TLSMode != "disable" || !c.HealthEnabled || c.HealthIntervalSeconds != 300 {
		t.Fatalf("defaults wrong: %+v", c)
	}
	var enc string
	db.QueryRow(`SELECT password_enc FROM database_connections`).Scan(&enc)
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "s3cret") {
		t.Fatalf("password not encrypted: %q", enc)
	}
	my := pgInput("prod-my")
	my.Type = domain.MySQL
	c2, _ := s.Create(context.Background(), my)
	if c2.Port != 3306 {
		t.Fatalf("mysql default port = %d", c2.Port)
	}
}

func TestValidation(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	mut := map[string]func(*Input){
		"blank name":     func(i *Input) { i.Name = "  " },
		"bad type":       func(i *Input) { i.Type = "oracle" },
		"no host":        func(i *Input) { i.Host = "" },
		"host dash":      func(i *Input) { i.Host = "-x" },
		"bad port":       func(i *Input) { i.Port = 70000 },
		"no user":        func(i *Input) { i.Username = "" },
		"no database":    func(i *Input) { i.Database = "" },
		"db dash":        func(i *Input) { i.Database = "-x" },
		"bad tls":        func(i *Input) { i.TLSMode = "maybe" },
		"short interval": func(i *Input) { i.HealthIntervalSeconds = 5 },
		"no password":    func(i *Input) { i.Password = "" },
		"newline in pw":  func(i *Input) { i.Password = "a\nb" },
	}
	for name, m := range mut {
		in := pgInput("x")
		m(&in)
		_, err := s.Create(ctx, in)
		var v *ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%s: want ValidationError, got %v", name, err)
		}
	}
}

func TestDuplicateNameAndUpdateKeepsPassword(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	if _, err := s.Create(ctx, pgInput("a")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
	in := pgInput("a2")
	in.Password = "" // tidak diubah
	in.Host = "other.local"
	upd, err := s.Update(ctx, c.ID, in)
	if err != nil || upd.Host != "other.local" || upd.Name != "a2" {
		t.Fatalf("update: %+v %v", upd, err)
	}
	tg, err := s.Target(ctx, c.ID)
	if err != nil || tg.Password != "s3cret" || tg.Host != "other.local" || tg.Type != domain.Postgres {
		t.Fatalf("target: %+v %v", tg, err)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestPublicHidesPassword(t *testing.T) {
	s, _ := newStore(t)
	c, _ := s.Create(context.Background(), pgInput("a"))
	p := c.Public()
	if !p.PasswordSet {
		t.Fatal("password_set must be true")
	}
}

func TestDeleteBlockedByJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,connection_id,created_at,updated_at) VALUES('j','Nightly DB','database',?,'x','x')`, c.ID)
	err := s.Delete(ctx, c.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) || inUse.Jobs[0] != "Nightly DB" {
		t.Fatalf("want InUseError, got %v", err)
	}
	db.Exec(`DELETE FROM backup_jobs`)
	if err := s.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestListMonitored(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, pgInput("a"))
	off := pgInput("b")
	f := false
	off.HealthEnabled = &f
	s.Create(ctx, off)
	list, err := s.ListMonitored(ctx)
	if err != nil || len(list) != 1 || list[0].ID != a.ID || list[0].Interval != 300*time.Second || list[0].Target.Password != "s3cret" {
		t.Fatalf("monitored = %+v err=%v", list, err)
	}
}

func TestTargetFromInput(t *testing.T) {
	in := pgInput("x")
	in.Port = 6543
	tg := TargetFromInput(in)
	if tg.Port != 6543 || tg.Database != "appdb" || tg.Password != "s3cret" {
		t.Fatalf("%+v", tg)
	}
}

func TestDuplicateCopiesSettingsAndPassword(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	in := pgInput("prod-pg")
	in.Host, in.Port, in.TLSMode = "db.example", 6543, "require"
	off := false
	in.HealthEnabled, in.HealthIntervalSeconds = &off, 600
	src, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := s.Duplicate(ctx, src.ID, "prod-pg-2", "otherdb")
	if err != nil {
		t.Fatal(err)
	}
	if dup.ID == src.ID || dup.Name != "prod-pg-2" || dup.Database != "otherdb" {
		t.Fatalf("name/db/id: %+v", dup)
	}
	if dup.Host != "db.example" || dup.Port != 6543 || dup.TLSMode != "require" || dup.Username != "backup" ||
		dup.HealthEnabled || dup.HealthIntervalSeconds != 600 {
		t.Fatalf("settings not copied: %+v", dup)
	}
	got, err := s.Get(ctx, dup.ID)
	if err != nil || got.Password != "s3cret" {
		t.Fatalf("password not copied: %v %q", err, got.Password)
	}
	if _, err := s.Duplicate(ctx, src.ID, "prod-pg", "x"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("name taken: %v", err)
	}
	if _, err := s.Duplicate(ctx, src.ID, "n3", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty database: %v", err)
	}
	if _, err := s.Duplicate(ctx, "nope", "n4", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown source: %v", err)
	}
}
