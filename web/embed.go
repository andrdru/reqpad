package web

import "embed"

// FS holds the embedded web UI assets.
//
//go:embed index.html
var FS embed.FS
