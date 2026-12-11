// Package web embeds the single-page control panel so ClashRev ships as one
// static binary.
package web

import "embed"

// FS contains the frontend assets served by the HTTP server.
//
//go:embed index.html app.js styles.css favicon.svg worldCountries.json
var FS embed.FS
