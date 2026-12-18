package files

import (
	"path/filepath"
	"strings"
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
	p := jsonString(t.TempDir())
	cases := []struct{ name, raw, want string }{
		{"empty object", `{}`, "at least one path"},
		{"empty paths", `{"paths":[]}`, "at least one path"},
		{"relative path", `{"paths":["relative/dir"]}`, "must be absolute"},
		{"invalid symlinks", `{"paths":[` + p + `],"symlinks":"preserve"}`, "symlinks must be"},
		{"unknown field", `{"paths":[` + p + `],"unknown":1}`, "unknown field"},
		{"not json", `not json`, "invalid files config"},
		{"bad exclude glob", `{"paths":[` + p + `],"exclude":["[abc"]}`, `"[abc"`},
		{"bad include glob", `{"paths":[` + p + `],"include":["ok","[x"]}`, `"[x"`},
	}
	for _, c := range cases {
		_, err := ParseConfig(c.raw)
		if err == nil {
			t.Errorf("%s: expected error", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not contain %q", c.name, err, c.want)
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
