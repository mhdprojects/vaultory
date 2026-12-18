// Package files menelusuri sumber file/folder dengan aturan include/exclude.
package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
)

type SymlinkPolicy string

const (
	SymlinkSkip   SymlinkPolicy = "skip"
	SymlinkFollow SymlinkPolicy = "follow" // hanya symlink ke file; symlink ke direktori dilewati
)

type Config struct {
	Paths           []string      `json:"paths"`
	Include         []string      `json:"include"`
	Exclude         []string      `json:"exclude"`
	IncludeHidden   bool          `json:"include_hidden"`
	Symlinks        SymlinkPolicy `json:"symlinks"`
	FailOnReadError bool          `json:"fail_on_read_error"`
}

func (c Config) Rules() Rules { return Rules{Include: c.Include, Exclude: c.Exclude} }

// ParseConfig mem-parse files_config_json dengan default: include_hidden=true, symlinks=skip.
func ParseConfig(raw string) (Config, error) {
	cfg := Config{IncludeHidden: true, Symlinks: SymlinkSkip}
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid files config: %w", err)
	}
	if len(cfg.Paths) == 0 {
		return Config{}, errors.New("files config: at least one path is required")
	}
	for _, p := range cfg.Paths {
		if !filepath.IsAbs(p) {
			return Config{}, fmt.Errorf("files config: path %q must be absolute", p)
		}
	}
	for _, list := range [][]string{cfg.Include, cfg.Exclude} {
		for _, pat := range list {
			if _, err := path.Match(pat, ""); errors.Is(err, path.ErrBadPattern) {
				return Config{}, fmt.Errorf("files config: invalid glob pattern %q: %w", pat, err)
			}
		}
	}
	switch cfg.Symlinks {
	case SymlinkSkip, SymlinkFollow:
	case "":
		cfg.Symlinks = SymlinkSkip
	default:
		return Config{}, fmt.Errorf("files config: symlinks must be %q or %q", SymlinkSkip, SymlinkFollow)
	}
	return cfg, nil
}
