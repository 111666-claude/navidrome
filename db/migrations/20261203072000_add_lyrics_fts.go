package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(upAddLyricsFts, downAddLyricsFts)
}

func upAddLyricsFts(ctx context.Context, tx *sql.Tx) error {
	// The lyrics index is optional (Search.Lyrics) and maintained by the application, not by
	// triggers: indexing needs Go-side parsing of the structured lyrics column, and keeping the
	// table empty here makes enabling the feature a no-cost choice until the first startup
	// reconciliation backfills it. It is a standalone FTS5 table whose rowid mirrors
	// media_file.rowid, so it stores its own text copy and supports plain DELETE, snippet() and
	// full rebuilds.
	_, err := tx.ExecContext(ctx, `
		CREATE VIRTUAL TABLE IF NOT EXISTS media_file_lyrics_fts USING fts5(
			lyrics,
			content_rowid='rowid',
			tokenize='unicode61 remove_diacritics 2'
		)
	`)
	if err != nil {
		return fmt.Errorf("creating media_file_lyrics_fts: %w", err)
	}
	return nil
}

func downAddLyricsFts(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS media_file_lyrics_fts")
	return err
}
