package web

import (
	"embed"
	"io/fs"
)

// dist is the built frontend (web/ in the repo root, built with `make web`).
//
//go:embed all:dist
var dist embed.FS

func assets() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
