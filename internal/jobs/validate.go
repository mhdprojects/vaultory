package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	_ "time/tzdata" // zona waktu tersedia juga di Windows/minimal container
	"unicode"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"vaultory/internal/backup/files"
	"vaultory/internal/storage"
)

const (
	maxNameRunes     = 64
	maxDescRunes     = 500
	maxCronLen       = 100
	maxTimezoneLen   = 64
	maxFilesConfig   = 64 << 10
	maxDestinations  = 20
	maxKeepLast      = 10000
	maxKeepDays      = 36500
	minScheduleEvery = time.Minute
)

func bad(format string, a ...any) error { return &ValidationError{Msg: fmt.Sprintf(format, a...)} }

// parser sama dengan yang dipakai scheduler: 5-field standar + descriptor (@daily, @every 1h, ...).
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func hasControl(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 }

// ValidateCron menerima ekspresi 5-field standar dan descriptor. Menolak field detik, prefix
// TZ=/CRON_TZ= (zona waktu ada di field timezone), interval @every di bawah 1 menit, dan
// ekspresi yang tidak pernah menyala.
func ValidateCron(expr string) error {
	if len(expr) > maxCronLen || hasControl(expr) {
		return bad("schedule_cron is invalid")
	}
	up := strings.ToUpper(expr)
	if strings.HasPrefix(up, "TZ=") || strings.HasPrefix(up, "CRON_TZ=") {
		return bad("schedule_cron must not contain a TZ= prefix; use the timezone field")
	}
	sched, err := parser.Parse(expr)
	if err != nil {
		return bad("schedule_cron is invalid: %v", err)
	}
	if c, ok := sched.(cron.ConstantDelaySchedule); ok && c.Delay < minScheduleEvery {
		return bad("schedule_cron interval must be at least 1 minute")
	}
	if sched.Next(time.Now()).IsZero() {
		return bad("schedule_cron never fires")
	}
	return nil
}

func checkOptionalInt(name string, p *int, max int) error {
	if p != nil && (*p < 1 || *p > max) {
		return bad("%s must be between 1 and %d", name, max)
	}
	return nil
}

// canonicalFilesConfig memvalidasi files_config lewat files.ParseConfig, menolak data setelah
// nilai JSON pertama, lalu mengembalikan bentuk ringkas (tanpa whitespace berlebih) untuk disimpan.
func canonicalFilesConfig(raw json.RawMessage) (json.RawMessage, error) {
	if _, err := files.ParseConfig(string(raw)); err != nil {
		return nil, bad("%v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var first json.RawMessage
	if err := dec.Decode(&first); err != nil {
		return nil, bad("invalid files config: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, bad("invalid files config: unexpected data after the JSON value")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, first); err != nil {
		return nil, bad("invalid files config: %v", err)
	}
	return json.RawMessage(buf.Bytes()), nil
}

// normalize menerapkan default dan memvalidasi tanpa menyentuh DB. Input diubah di tempat;
// slice Destinations disalin sehingga milik pemanggil tidak berubah.
func normalize(in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	if l := utf8.RuneCountInString(in.Name); l < 1 || l > maxNameRunes {
		return bad("name must be 1-%d characters", maxNameRunes)
	}
	if hasControl(in.Name) {
		return bad("name contains control characters")
	}
	in.Description = strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(in.Description) > maxDescRunes {
		return bad("description must be at most %d characters", maxDescRunes)
	}
	if strings.IndexFunc(in.Description, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) >= 0 {
		return bad("description contains control characters")
	}
	switch in.Type {
	case TypeDatabase:
		in.ConnectionID = strings.TrimSpace(in.ConnectionID)
		if in.ConnectionID == "" {
			return bad("connection_id is required for database jobs")
		}
		in.FilesConfig = nil
	case TypeFiles:
		if len(in.FilesConfig) == 0 {
			return bad("files_config is required for files jobs")
		}
		if len(in.FilesConfig) > maxFilesConfig {
			return bad("files_config is too large")
		}
		canon, err := canonicalFilesConfig(in.FilesConfig)
		if err != nil {
			return err
		}
		in.FilesConfig = canon
		in.ConnectionID = ""
	default:
		return bad("job_type must be database or files")
	}
	if in.ZipLevel == nil {
		six := 6
		in.ZipLevel = &six
	}
	if *in.ZipLevel < 0 || *in.ZipLevel > 9 {
		return bad("zip_level must be between 0 and 9")
	}
	in.Timezone = strings.TrimSpace(in.Timezone)
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if len(in.Timezone) > maxTimezoneLen || hasControl(in.Timezone) || strings.EqualFold(in.Timezone, "local") {
		return bad("unknown timezone %q", in.Timezone)
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil {
		return bad("unknown timezone %q", in.Timezone)
	}
	in.ScheduleCron = strings.TrimSpace(in.ScheduleCron)
	if in.ScheduleCron != "" {
		if err := ValidateCron(in.ScheduleCron); err != nil {
			return err
		}
	}
	if err := checkOptionalInt("retention_keep_last", in.RetentionKeepLast, maxKeepLast); err != nil {
		return err
	}
	if err := checkOptionalInt("retention_keep_days", in.RetentionKeepDays, maxKeepDays); err != nil {
		return err
	}
	if len(in.Destinations) == 0 {
		return bad("at least one destination is required")
	}
	if len(in.Destinations) > maxDestinations {
		return bad("at most %d destinations are allowed", maxDestinations)
	}
	dests := make([]Destination, len(in.Destinations))
	copy(dests, in.Destinations)
	in.Destinations = dests
	seen := map[string]bool{}
	for i := range in.Destinations {
		d := &in.Destinations[i]
		d.AccountID = strings.TrimSpace(d.AccountID)
		if d.AccountID == "" {
			return bad("destination account_id is required")
		}
		if seen[d.AccountID] {
			return bad("the same storage account cannot be used twice in one job")
		}
		seen[d.AccountID] = true
		if d.RemoteDir != strings.TrimSpace(d.RemoteDir) {
			return bad("destination remote_dir must not have leading or trailing whitespace")
		}
		if strings.HasPrefix(d.RemoteDir, "/") {
			return bad("destination remote_dir must be relative (no leading /); leave it empty for the account root")
		}
		dir, err := storage.CleanPrefix(d.RemoteDir)
		if err != nil {
			return bad("destination remote_dir is invalid: %v", err)
		}
		d.RemoteDir = dir
	}
	return nil
}

// checkReferences memastikan koneksi dan akun yang dirujuk benar-benar ada (di dalam transaksi tulis).
func checkReferences(ctx context.Context, c *sql.Conn, in Input) error {
	var n int
	if in.Type == TypeDatabase {
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM database_connections WHERE id = ?`, in.ConnectionID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return bad("connection not found")
		}
	}
	for _, d := range in.Destinations {
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM storage_accounts WHERE id = ?`, d.AccountID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return bad("storage account %q not found", d.AccountID)
		}
	}
	return nil
}
