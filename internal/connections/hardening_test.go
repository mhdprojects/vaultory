package connections

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"vaultory/internal/domain"
)

func TestStrictValidation(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	cases := map[string]func(*Input){
		"host space":   func(i *Input) { i.Host = "a b" },
		"host ctrl":    func(i *Input) { i.Host = "a\tb" },
		"name ctrl":    func(i *Input) { i.Name = "a\x01b" },
		"name long":    func(i *Input) { i.Name = strings.Repeat("x", 65) },
		"user dash":    func(i *Input) { i.Username = "-u" },
		"pg db eq":     func(i *Input) { i.Database = "host=x" },
		"pg db space":  func(i *Input) { i.Database = "a b" },
		"pg db uri":    func(i *Input) { i.Database = "PostgreSQL://x" },
		"db ctrl":      func(i *Input) { i.Database = "a\nb" },
		"tooldir ctrl": func(i *Input) { i.ToolDir = "a\x00b" },
		"neg port":     func(i *Input) { i.Port = -1 },
	}
	for name, m := range cases {
		in := pgInput("x")
		m(&in)
		if _, err := s.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestPublicJSONHasNoPassword(t *testing.T) {
	s, _ := newStore(t)
	c, _ := s.Create(context.Background(), pgInput("a"))
	for _, v := range []any{c, c.Public()} {
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "s3cret") || strings.Contains(strings.ToLower(string(b)), `"password":`) {
			t.Fatalf("password leaked: %s", b)
		}
	}
}

func TestUnreadablePasswordToleranceAndRepair(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	if _, err := db.Exec(`UPDATE database_connections SET password_enc='v1:garbage'`); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 || !list[0].PasswordUnreadable || list[0].Password != "" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if p := list[0].Public(); !p.PasswordSet || !p.PasswordUnreadable {
		t.Fatalf("public: %+v", p)
	}
	if _, err := s.Get(ctx, c.ID); !errors.Is(err, ErrSecretsUnreadable) {
		t.Fatalf("get: %v", err)
	}
	if _, err := s.Target(ctx, c.ID); !errors.Is(err, ErrSecretsUnreadable) {
		t.Fatalf("target: %v", err)
	}
	if m, _ := s.ListMonitored(ctx); len(m) != 0 {
		t.Fatalf("unreadable must not be monitored: %+v", m)
	}
	// edit tanpa password tidak memperbaiki, tapi diizinkan
	in := pgInput("a")
	in.Password = ""
	in.Host = "h2"
	u, err := s.Update(ctx, c.ID, in)
	if err != nil || !u.PasswordUnreadable || u.Host != "h2" {
		t.Fatalf("edit: %+v %v", u, err)
	}
	// perbaikan dengan password baru
	in.Password = "newpw"
	if _, err := s.Update(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	tg, err := s.Target(ctx, c.ID)
	if err != nil || tg.Password != "newpw" {
		t.Fatalf("repair: %+v %v", tg, err)
	}
}

func TestUpdateDuplicateNameAndFKMapping(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	s.Create(ctx, pgInput("a"))
	b, _ := s.Create(ctx, pgInput("b"))
	if _, err := s.Update(ctx, b.ID, pgInput("a")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
	// FK RESTRICT tanpa job yang terdaftar -> InUseError kosong (simulasi via trigger tidak perlu: pakai job lalu cek pesan)
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,connection_id,created_at,updated_at) VALUES('j','J','database',?,'x','x')`, b.ID)
	err := s.Delete(ctx, b.ID)
	var in *InUseError
	if !errors.As(err, &in) || len(in.Jobs) != 1 {
		t.Fatalf("got %v", err)
	}
	if UserMessage(err) == "" || UserMessage(errors.New("boom")) != "internal error" {
		t.Fatal("UserMessage")
	}
	if err := s.Delete(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	_ = domain.Postgres
}
