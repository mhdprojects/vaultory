package files

import "testing"

func TestExcluded(t *testing.T) {
	r := Rules{Exclude: []string{".git/", "node_modules/", "*.tmp", "build/out.bin"}}
	cases := []struct {
		rel   string
		isDir bool
		want  bool
	}{
		{".git", true, true},
		{"src/.git", true, true},
		{".git", false, false}, // file bernama .git tidak terkena pola direktori
		{"node_modules", true, true},
		{"a/b.tmp", false, true},
		{"a/b.go", false, false},
		{"vendor", true, false},
		{"build/out.bin", false, true},
		{"x/build/out.bin", false, false}, // pola ber-slash dicocokkan ke path relatif penuh
	}
	for _, c := range cases {
		if got := r.Excluded(c.rel, c.isDir); got != c.want {
			t.Errorf("Excluded(%q, dir=%v) = %v, want %v", c.rel, c.isDir, got, c.want)
		}
	}
}

func TestIncludeFile(t *testing.T) {
	r := Rules{Include: []string{"*.go", "docs/"}}
	cases := map[string]bool{
		"main.go":         true,
		"pkg/x.go":        true,
		"docs/readme.txt": true,
		"docs/a/b.txt":    true,
		"other/x.txt":     false,
		"readme.md":       false,
	}
	for rel, want := range cases {
		if got := r.IncludeFile(rel); got != want {
			t.Errorf("IncludeFile(%q) = %v, want %v", rel, got, want)
		}
	}
	if !(Rules{}).IncludeFile("anything") {
		t.Error("empty include must include everything")
	}
}
