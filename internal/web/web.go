package web

import "embed"

// Static is the web player (index.html, app.js, app.css).
//
//go:embed static
var Static embed.FS
