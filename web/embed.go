// Package web embeds the static UI.
package web

import "embed"

// Static holds the UI under "static/".
//
//go:embed static
var Static embed.FS
