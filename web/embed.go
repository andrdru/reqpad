package web

import "embed"

// FS holds the embedded web UI assets.
//
//go:embed index.html app.js style.css vendor/bootstrap.min.css
var FS embed.FS
