package main

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedFrontend embed.FS

func frontendSubFS() fs.FS {
	sub, err := fs.Sub(embeddedFrontend, "dist")
	if err != nil {
		return nil
	}
	return sub
}
