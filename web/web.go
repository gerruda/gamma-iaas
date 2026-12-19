// Package web встраивает шаблоны и статику портала в бинарь.
package web

import "embed"

// FS содержит каталоги templates и static.
//
//go:embed templates static
var FS embed.FS
