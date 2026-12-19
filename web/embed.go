// Package web menyematkan hasil build frontend (web/dist) ke dalam binary.
package web

import (
	"embed"
	"io/fs"
)

// all: agar direktori tetap valid untuk go:embed pada checkout bersih yang hanya berisi dist/.gitkeep
// (build tanpa frontend → handler SPA menyajikan halaman placeholder).
//
//go:embed all:dist
var distFS embed.FS

// Dist mengembalikan isi folder dist (root berisi index.html bila frontend sudah di-build).
func Dist() (fs.FS, error) { return fs.Sub(distFS, "dist") }
