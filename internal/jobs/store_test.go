package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
)

func seed(t *testing.T, db *sql.DB) (connID, acc1, acc2 string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO database_connections(id,name,db_type,host,port,username,password_enc,database_name,created_at,updated_at)
		VALUES('c1','pg','postgres','h',5432,'u','enc','d','x','x')`); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][2]string{{"a1", "gdrive-1"}, {"a2", "gdrive-2"}} {
		if _, err := db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?, 'gdrive','x','x')`, a[0], a[1]); err != nil {
			t.Fatal(err)
		}
	}
	return "c1", "a1", "a2"
}

func dbInput(conn, acc string) Input {
	return Input{Name: "Nightly PG", Type: TypeDatabase, ConnectionID: conn,
		Destinations: []Destination{{AccountID: acc, RemoteDir: "pg"}}}
}

func TestCreateDatabaseJobWithDefaults(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	j, err := s.Create(context.Background(), dbInput(conn, a1))
	if err != nil {
		t.Fatal(err)
	}
	if j.ZipLevel != 6 || j.Timezone != "UTC" || !j.Enabled || j.ScheduleCron != "" || j.AllowOverlap {
		t.Fatalf("defaults wrong: %+v", j)
	}
	if len(j.Destinations) != 1 || j.Destinations[0].AccountID != a1 || j.Destinations[0].RemoteDir != "pg" {
		t.Fatalf("destinations: %+v", j.Destinations)
	}
}

func TestDifferentJobsUseDifferentAccountsOfSameProvider(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	jobA, _ := s.Create(ctx, dbInput(conn, a1))
	in := dbInput(conn, a2)
	in.Name = "Nightly B"
	jobB, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	gotA, _ := s.Get(ctx, jobA.ID)
	gotB, _ := s.Get(ctx, jobB.ID)
	if gotA.Destinations[0].AccountID != a1 || gotB.Destinations[0].AccountID != a2 {
		t.Fatalf("accounts crossed: %+v / %+v", gotA.Destinations, gotB.Destinations)
	}
}

func TestMultipleDestinationsPerJob(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	in := dbInput(conn, a1)
	in.Destinations = append(in.Destinations, Destination{AccountID: a2})
	j, err := NewStore(db).Create(context.Background(), in)
	if err != nil || len(j.Destinations) != 2 {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestFilesJob(t *testing.T) {
	db := dbtest.New(t)
	_, a1, _ := seed(t, db)
	s := NewStore(db)
	cfg, _ := json.Marshal(map[string]any{"paths": []string{t.TempDir()}}) // absolut di semua OS
	in := Input{Name: "Docs", Type: TypeFiles, FilesConfig: cfg,
		Destinations: []Destination{{AccountID: a1}}}
	j, err := s.Create(context.Background(), in)
	if err != nil || j.ConnectionID != "" || string(j.FilesConfig) != string(cfg) {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestValidationFailures(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	zero, big, neg := 0, 10001, -1
	cases := map[string]func(*Input){
		"blank name":          func(i *Input) { i.Name = " " },
		"long name":           func(i *Input) { i.Name = strings.Repeat("é", 65) },
		"control name":        func(i *Input) { i.Name = "a\x00b" },
		"long description":    func(i *Input) { i.Description = strings.Repeat("d", 501) },
		"bad type":            func(i *Input) { i.Type = "x" },
		"db job no conn":      func(i *Input) { i.ConnectionID = "" },
		"unknown connection":  func(i *Input) { i.ConnectionID = "nope" },
		"files job no config": func(i *Input) { i.Type = TypeFiles; i.ConnectionID = ""; i.FilesConfig = nil },
		"files bad config": func(i *Input) {
			i.Type = TypeFiles
			i.ConnectionID = ""
			i.FilesConfig = json.RawMessage(`{"paths":["rel"]}`)
		},
		"files unknown field": func(i *Input) {
			i.Type = TypeFiles
			i.ConnectionID = ""
			p, _ := json.Marshal(t.TempDir())
			i.FilesConfig = json.RawMessage(`{"paths":[` + string(p) + `],"password":"x"}`)
		},
		"no destinations":   func(i *Input) { i.Destinations = nil },
		"unknown account":   func(i *Input) { i.Destinations = []Destination{{AccountID: "nope"}} },
		"blank account":     func(i *Input) { i.Destinations = []Destination{{AccountID: " "}} },
		"duplicate account": func(i *Input) { i.Destinations = []Destination{{AccountID: a1}, {AccountID: a1}} },
		"traversal remote":  func(i *Input) { i.Destinations = []Destination{{AccountID: a1, RemoteDir: "../x"}} },
		"bad cron":          func(i *Input) { i.ScheduleCron = "not a cron" },
		"seconds field":     func(i *Input) { i.ScheduleCron = "*/5 * * * * *" },
		"sub-minute every":  func(i *Input) { i.ScheduleCron = "@every 30s" },
		"tz prefix":         func(i *Input) { i.ScheduleCron = "TZ=UTC 0 2 * * *" },
		"never fires":       func(i *Input) { i.ScheduleCron = "0 0 31 2 *" },
		"bad timezone":      func(i *Input) { i.Timezone = "Mars/Base" },
		"local timezone":    func(i *Input) { i.Timezone = "Local" },
		"zip level":         func(i *Input) { l := 10; i.ZipLevel = &l },
		"zip negative":      func(i *Input) { i.ZipLevel = &neg },
		"keep last zero":    func(i *Input) { i.RetentionKeepLast = &zero },
		"keep last neg":     func(i *Input) { i.RetentionKeepLast = &neg },
		"keep last huge":    func(i *Input) { i.RetentionKeepLast = &big },
		"keep days zero":    func(i *Input) { i.RetentionKeepDays = &zero },
		"keep days huge":    func(i *Input) { d := 36501; i.RetentionKeepDays = &d },
	}
	for name, mut := range cases {
		in := dbInput(conn, a1)
		mut(&in)
		_, err := s.Create(context.Background(), in)
		var v *ValidationError
		if !errors.As(err, &v) || !errors.Is(err, ErrInvalid) || UserMessage(err) != v.Msg || v.Msg == "" {
			t.Errorf("%s: want ValidationError wrapping ErrInvalid, got %v", name, err)
		}
	}
	if all, _ := s.List(context.Background()); len(all) != 0 {
		t.Fatalf("invalid inputs created %d jobs", len(all))
	}
}

func TestScheduleAndRetentionAccepted(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	in := dbInput(conn, a1)
	in.ScheduleCron = "0 23 * * *"
	in.Timezone = "Asia/Jakarta"
	kl, kd := 7, 30
	in.RetentionKeepLast, in.RetentionKeepDays = &kl, &kd
	j, err := NewStore(db).Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if j.ScheduleCron != "0 23 * * *" || j.Timezone != "Asia/Jakarta" || *j.RetentionKeepLast != 7 || *j.RetentionKeepDays != 30 {
		t.Fatalf("%+v", j)
	}
	for i, expr := range []string{"@daily", "@every 1h", "@every 1m", "*/5 * * * *"} {
		in2 := dbInput(conn, a1)
		in2.Name = "macro" + string(rune('a'+i))
		in2.ScheduleCron = expr
		if _, err := NewStore(db).Create(context.Background(), in2); err != nil {
			t.Fatalf("%q must be accepted: %v", expr, err)
		}
	}
}

func TestUpdateReplacesDestinations(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	in := dbInput(conn, a2)
	in.Name = "Renamed"
	upd, err := s.Update(ctx, j.ID, in)
	if err != nil || upd.Name != "Renamed" || len(upd.Destinations) != 1 || upd.Destinations[0].AccountID != a2 {
		t.Fatalf("%+v %v", upd, err)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestUpdateFailureLeavesJobUntouched(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	other := dbInput(conn, a2)
	other.Name = "Other"
	s.Create(ctx, other)

	in := dbInput(conn, a2)
	in.Name = "Other" // bentrok nama
	if _, err := s.Update(ctx, j.ID, in); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
	in = dbInput(conn, a2)
	in.Destinations = []Destination{{AccountID: a2}, {AccountID: "ghost"}}
	if _, err := s.Update(ctx, j.ID, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.Name != "Nightly PG" || len(got.Destinations) != 1 || got.Destinations[0].AccountID != a1 {
		t.Fatalf("job mutated by failed update: %+v", got)
	}
}

func TestForeignKeyFailuresMapToInvalid(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	// Simulasi race: referensi hilang antara cek dan tulis tidak bisa dibuat langsung, jadi uji mapper-nya.
	if !isForeignKey(errors.New("FOREIGN KEY constraint failed")) {
		t.Fatal("isForeignKey must match message")
	}
	in := dbInput("nope", a1)
	if _, err := s.Update(ctx, j.ID, in); !errors.Is(err, ErrInvalid) || UserMessage(err) != "connection not found" {
		t.Fatalf("got %v", err)
	}
}

func TestDuplicateName(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	s.Create(context.Background(), dbInput(conn, a1))
	if _, err := s.Create(context.Background(), dbInput(conn, a1)); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestListAndListScheduled(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	s.Create(ctx, dbInput(conn, a1))
	sched := dbInput(conn, a1)
	sched.Name = "Scheduled"
	sched.ScheduleCron = "0 2 * * *"
	sched.Destinations = append(sched.Destinations, Destination{AccountID: a2})
	s.Create(ctx, sched)
	off := dbInput(conn, a1)
	off.Name = "Off"
	off.ScheduleCron = "0 3 * * *"
	f := false
	off.Enabled = &f
	s.Create(ctx, off)

	all, err := s.List(ctx)
	if err != nil || len(all) != 3 || len(all[0].Destinations) != 1 {
		t.Fatalf("list = %d %v", len(all), err)
	}
	scheduled, err := s.ListScheduled(ctx)
	if err != nil || len(scheduled) != 1 || scheduled[0].Name != "Scheduled" || len(scheduled[0].Destinations) != 2 {
		t.Fatalf("scheduled = %+v %v", scheduled, err)
	}
}

func TestDeleteBlockedWhileExecutionActive(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	db.Exec(`INSERT INTO backup_executions(id,job_id,trigger_type,status,queued_at) VALUES('e1',?, 'manual','running','x')`, j.ID)
	if err := s.Delete(ctx, j.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	db.Exec(`UPDATE backup_executions SET status='succeeded'`)
	if err := s.Delete(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM backup_executions`).Scan(&n)
	if n != 0 {
		t.Fatalf("history not cascaded: %d", n)
	}
	if err := s.Delete(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: want ErrNotFound, got %v", err)
	}
}

func TestOnChangeCallback(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	n := 0
	s.OnChange = func() { n++ }
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	s.Update(ctx, j.ID, dbInput(conn, a1))
	s.Delete(ctx, j.ID)
	if n != 3 {
		t.Fatalf("OnChange called %d times, want 3", n)
	}
	// kegagalan tidak memanggil OnChange
	s.Create(ctx, Input{})
	s.Delete(ctx, "missing")
	if n != 3 {
		t.Fatalf("OnChange fired on failure: %d", n)
	}
}

func TestJobJSONNeverContainsSecrets(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	if _, err := db.Exec(`UPDATE database_connections SET password_enc='SUPERSECRET-ENC'`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	j, err := s.Create(context.Background(), dbInput(conn, a1))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(j)
	low := strings.ToLower(string(b))
	if strings.Contains(low, "secret") || strings.Contains(low, "password") {
		t.Fatalf("job json leaks secrets: %s", b)
	}
	var cfg string
	db.QueryRow(`SELECT files_config_json FROM backup_jobs WHERE id=?`, j.ID).Scan(&cfg)
	if cfg != "" {
		t.Fatalf("database job must not store files config: %q", cfg)
	}
}

func TestInputNotMutatedAndClock(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.SetClock(func() time.Time { return fixed })
	in := dbInput(conn, a1)
	in.Destinations[0].RemoteDir = "pg/"
	j, err := s.Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if in.Destinations[0].RemoteDir != "pg/" {
		t.Fatalf("caller destinations mutated: %+v", in.Destinations)
	}
	if j.Destinations[0].RemoteDir != "pg" || !j.CreatedAt.Equal(fixed) {
		t.Fatalf("%+v", j)
	}
}

func TestUserMessage(t *testing.T) {
	if UserMessage(ErrNameTaken) == "" || UserMessage(errors.New("sqlite boom")) != "internal error" {
		t.Fatal("UserMessage mapping wrong")
	}
	if UserMessage(&InUseError{}) == "" {
		t.Fatal("InUseError message empty")
	}
}
