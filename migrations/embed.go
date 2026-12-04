package migrations

import "embed"

// FS embeds all ordered forward-only SQL migration files so binaries and
// integration tests never depend on working-directory relative paths.
//
//go:embed *.sql
var FS embed.FS
