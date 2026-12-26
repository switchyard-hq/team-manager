// Package database embeds the SQL migrations so the binary carries them and
// can migrate the database at startup (database.migrate in the config).
package database

import (
	"embed"
	"io/fs"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations returns the goose migrations (migrations/*.sql), applied in
// file-name order.
func Migrations() fs.FS {
	migrations, err := fs.Sub(files, "migrations")
	if err != nil {
		panic(err) // unreachable: the directory is embedded at build time
	}
	return migrations
}
