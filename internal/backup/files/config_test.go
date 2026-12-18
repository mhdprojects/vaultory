package files

import (
	"path/filepath"
	"testing"
)

func TestParseConfigDefaults(t *testing.T) {
	root := t.TempDir()
	raw := `{"paths":[` + jsonString(root) + `]}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IncludeHidden || cfg.Symlinks != SymlinkSkip || cfg.FailOnReadError {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

func TestParseConfigOverrides(t *testing.T) {
	root := t.TempDir()
	raw := `{"paths":[` + jsonString(root) + `],"include_hidden":false,"symlinks":"follow","exclude":["*.tmp"],"fail_on_read_error":true}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IncludeHidden || cfg.Symlinks != SymlinkFollow || !cfg.FailOnReadError || len(cfg.Exclude) != 1 {
		t.Fatalf("overrides wrong: %+v", cfg)
	}
}

func TestParseConfigInvalid(t *testing.T) {
	bad := []string{
		`{}`,
		`{"paths":[]}`,
		`{"paths":["relative/dir"]}`,
		`{"paths":["` + "/" + `"],"symlinks":"preserve"}`,
		`{"paths":["/"],"unknown":1}`,
		`not json`,
	}
	for _, raw := range bad {
		if _, err := ParseConfig(raw); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func jsonString(p string) string {
	// escape backslash untuk path Windows
	out := `"`
	for _, r := range filepath.ToSlash(p) {
		out += string(r)
	}
	return out + `"`
}
