package files

import (
	"path"
	"strings"
)

// Rules: semua path berupa path relatif dengan pemisah "/".
//
// Pola:
//   - berakhiran "/"  : hanya cocok untuk direktori (nama direktori di kedalaman mana pun, atau path relatif bila mengandung "/").
//   - mengandung "/"  : dicocokkan ke path relatif penuh (path.Match; "*" tidak melintasi "/").
//   - selain itu      : dicocokkan ke nama file/direktori saja.
type Rules struct {
	Include []string
	Exclude []string
}

func matchName(pattern, rel string) bool {
	if strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, rel)
		return ok
	}
	ok, _ := path.Match(pattern, path.Base(rel))
	return ok
}

func (r Rules) Excluded(rel string, isDir bool) bool {
	for _, p := range r.Exclude {
		if strings.HasSuffix(p, "/") {
			if isDir && matchName(strings.TrimSuffix(p, "/"), rel) {
				return true
			}
			continue
		}
		if matchName(p, rel) {
			return true
		}
	}
	return false
}

// IncludeFile: include kosong = semua file. Pola "dir/" meloloskan semua file di bawah direktori itu.
func (r Rules) IncludeFile(rel string) bool {
	if len(r.Include) == 0 {
		return true
	}
	for _, p := range r.Include {
		if strings.HasSuffix(p, "/") {
			d := strings.TrimSuffix(p, "/")
			for dir := path.Dir(rel); dir != "." && dir != "/"; dir = path.Dir(dir) {
				if matchName(d, dir) {
					return true
				}
			}
			continue
		}
		if matchName(p, rel) {
			return true
		}
	}
	return false
}
