// Package web holds the dashboard, built into the leftoff binary.
package web

import "embed"

// Files is the dashboard: index.html and assets/.
//
//go:embed index.html assets
var Files embed.FS
