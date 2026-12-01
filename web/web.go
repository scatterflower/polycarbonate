// Package web embeds the UI so polycarbonated ships as a single binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:static
var static embed.FS

func Static() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
