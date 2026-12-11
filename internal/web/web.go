// Package web holds the embedded templates and static assets.
package web

import "embed"

// FS contains templates/ and static/ for the built-in UI.
//
//go:embed templates/*.html static/*
var FS embed.FS
