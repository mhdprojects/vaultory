// Package tools menemukan dan memeriksa utilitas dump native.
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"vaultory/internal/backup/process"
	"vaultory/internal/domain"
)

type Flavor string

const (
	FlavorPostgres Flavor = "postgres"
	FlavorMySQL    Flavor = "mysql"
	FlavorMariaDB  Flavor = "mariadb"
)

type Version struct {
	Major, Minor int
	Patch        int // -1 bila tidak ada
	Flavor       Flavor
	Raw          string
}

func (v Version) String() string {
	if v.Patch >= 0 {
		return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

var verRe = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// ParseVersion mengambil angka versi pertama pada teks. Flavor hanya diisi bila teks menyebutkannya.
func ParseVersion(s string) (Version, error) {
	m := verRe.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("no version found in %q", strings.TrimSpace(s))
	}
	v := Version{Patch: -1, Raw: strings.TrimSpace(s)}
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		v.Patch, _ = strconv.Atoi(m[3])
	}
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "mariadb"):
		v.Flavor = FlavorMariaDB
	case strings.Contains(lower, "postgresql"):
		v.Flavor = FlavorPostgres
	}
	return v, nil
}

func DumpTool(t domain.DBType) string {
	switch t {
	case domain.Postgres:
		return "pg_dump"
	case domain.MySQL:
		return "mysqldump"
	case domain.MariaDB:
		return "mariadb-dump"
	}
	return ""
}

// Resolve mencari executable di dir (bila diisi) atau di PATH.
func Resolve(dir, name string) (string, error) {
	if dir == "" {
		p, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("%s not found in PATH", name)
		}
		return p, nil
	}
	candidates := []string{name}
	if runtime.GOOS == "windows" {
		candidates = []string{name + ".exe", name}
	}
	for _, c := range candidates {
		p := filepath.Join(dir, c)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("%s not found in %s", name, dir)
}

// DetectVersion menjalankan `<tool> --version` dan mem-parse hasilnya.
func DetectVersion(ctx context.Context, path string) (Version, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	if _, err := process.Run(ctx, process.Spec{Path: path, Args: []string{"--version"}}, &out); err != nil {
		return Version{}, err
	}
	return ParseVersion(out.String())
}
