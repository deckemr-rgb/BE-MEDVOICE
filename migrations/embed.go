// Package migrations meng-embed file SQL migrasi agar ikut dalam binary.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
