// Package web embeds the browser softphone and console.
package web

import "embed"

//go:embed static
var Files embed.FS
