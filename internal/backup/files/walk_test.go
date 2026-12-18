package files

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T) string {
	root := t.TempDir()
	for _, f := range []string{"a.txt", "b.tmp", ".hidden", "src/main.go", "src/.env", ".git/config", "node_modules/x/index.js"} {
		write(t, root, f, "x")
	}
	return root
}

func collect(t *testing.T, root string, cfg Config, rules Rules) ([]string, []Skip) {
	t.Helper()
	var got []string
	skipped, err := Walk(root, cfg, rules, func(e Entry) error {
		got = append(got, e.Rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	return got, skipped
}

func baseCfg() Config { return Config{IncludeHidden: true, Symlinks: SymlinkSkip} }

func TestWalkExcludes(t *testing.T) {
	got, _ := collect(t, tree(t), baseCfg(), Rules{Exclude: []string{".git/", "node_modules/", "*.tmp"}})
	want := []string{".hidden", "a.txt", "src/.env", "src/main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWalkHiddenOff(t *testing.T) {
	cfg := baseCfg()
	cfg.IncludeHidden = false
	got, _ := collect(t, tree(t), cfg, Rules{Exclude: []string{"node_modules/", "*.tmp"}})
	want := []string{"a.txt", "src/main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWalkInclude(t *testing.T) {
	got, _ := collect(t, tree(t), baseCfg(), Rules{Include: []string{"*.go"}, Exclude: []string{".git/", "node_modules/"}})
	if !reflect.DeepEqual(got, []string{"src/main.go"}) {
		t.Fatalf("got %v", got)
	}
}

func TestWalkSingleFileRoot(t *testing.T) {
	root := tree(t)
	got, _ := collect(t, filepath.Join(root, "a.txt"), baseCfg(), Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("got %v", got)
	}
}

func TestWalkMissingRootIsError(t *testing.T) {
	_, err := Walk(filepath.Join(t.TempDir(), "nope"), baseCfg(), Rules{}, func(Entry) error { return nil })
	if err == nil {
		t.Fatal("missing root must be an error")
	}
}

func TestWalkSymlinkPolicies(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "x")
	if err := os.Symlink(filepath.Join(root, "a.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	os.MkdirAll(filepath.Join(root, "d"), 0o755)
	os.Symlink(filepath.Join(root, "d"), filepath.Join(root, "dlink"))

	got, skipped := collect(t, root, baseCfg(), Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("skip policy got %v", got)
	}
	if len(skipped) != 2 {
		t.Fatalf("expected 2 skipped symlinks, got %v", skipped)
	}

	cfg := baseCfg()
	cfg.Symlinks = SymlinkFollow
	got, skipped = collect(t, root, cfg, Rules{})
	if !reflect.DeepEqual(got, []string{"a.txt", "link.txt"}) {
		t.Fatalf("follow policy got %v", got)
	}
	if len(skipped) != 1 { // symlink ke direktori tetap dilewati
		t.Fatalf("expected dir symlink skipped, got %v", skipped)
	}
}

func TestRootFileModeRejectsNonRegular(t *testing.T) {
	for _, m := range []fs.FileMode{fs.ModeNamedPipe, fs.ModeDevice, fs.ModeDevice | fs.ModeCharDevice, fs.ModeSocket} {
		if err := checkRegularRoot("x", m); err == nil {
			t.Errorf("mode %v: expected error", m)
		}
	}
	if err := checkRegularRoot("x", 0o644); err != nil {
		t.Errorf("regular: %v", err)
	}
}
