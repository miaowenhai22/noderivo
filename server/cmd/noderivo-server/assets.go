package main

import (
	"embed"
	"io/fs"
)

//go:embed all:ui
var bundle embed.FS

var embeddedUI = func() fs.FS {
	ui, err := fs.Sub(bundle, "ui")
	if err != nil {
		panic(err)
	}
	return ui
}()
