package persistence

import (
	"context"
	"fmt"
	"strings"

	"github.com/navidrome/navidrome/conf"
	. "github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/db/sqlrun"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
)

const (
	lyricsFtsTable  = "media_file_lyrics_fts"
	lyricsFtsColumn = "lyrics"
	// LyricsFTSActiveKey records whether the previous process had lyrics indexing enabled, so a
	// restart that flips Search.Lyrics knows whether the index may have drifted while disabled.
	LyricsFTSActiveKey = "LyricsFTSEnabled"
	// lyricsFtsRebuildBatch bounds one INSERT while backfilling, keeping a transaction's
	// parameter count below SQLite's limit even on very large libraries.
	lyricsFtsRebuildBatch = 500
	// lyricsSnippetContext is the number of tokens FTS5 keeps on each side of a match.
	lyricsSnippetContext = 12
)

// lyricsIndexEnabled reports whether the optional lyrics index is active. The legacy backend
// never uses FTS tables, so the index stays untouched and searches behave exactly as before.
func lyricsIndexEnabled() bool {
	return conf.Server().Search.Backend == "fts" && conf.Server().Search.Lyrics
}

// trimSearchQuery mirrors the normalization doSearch applies before dispatching a strategy.
func trimSearchQuery(q string) string {
	return strings.TrimSuffix(strings.TrimSpace(q), "*")
}

// upsertLyricsIndex replaces the lyrics FTS entry for rowID. It is a no-op while the feature is
// disabled, which also keeps rescans free of lyrics-index writes in that mode.
func (r *mediaFileRepository) upsertLyricsIndex(ctx context.Context, rowID int64, lyrics model.LyricList) error {
	if !lyricsIndexEnabled() {
		return nil
	}
	text := lyrics.PlainLyrics()
	if text == "" {
		return r.deleteLyricsIndex(ctx, rowID)
	}
	if err := r.deleteLyricsIndex(ctx, rowID); err != nil {
		return err
	}
	_, err := sqlrun.Exec(ctx, r.db, Expr(
		"INSERT INTO "+lyricsFtsTable+"(rowid, "+lyricsFtsColumn+") VALUES (?, ?)", rowID, text))
	return err
}

// deleteLyricsIndex removes one entry. The standalone FTS5 table stores its own text copy, so a
// rowid-keyed DELETE is enough and stays correct across process restarts regardless of whether
// the media_file row still exists.
func (r *mediaFileRepository) deleteLyricsIndex(ctx context.Context, rowID int64) error {
	if !lyricsIndexEnabled() {
		return nil
	}
	_, err := sqlrun.Exec(ctx, r.db, Expr("DELETE FROM "+lyricsFtsTable+" WHERE rowid = ?", rowID))
	return err
}

// lyricsFtsMatch builds the safe MATCH expression for the lyrics table, reusing the same query
// preprocessing as the other FTS tables.
func lyricsFtsMatch(query string) string {
	q, degraded := buildFTS5Query(query)
	if q == "" || degraded {
		return ""
	}
	return q
}

// lyricsRowidCore returns ranked media_file rowids whose lyrics match the query. The FTS table
// holds one entry per media_file rowid, so no deduplication is needed; bm25 orders relevance and
// rowid breaks ties so identical scores stay stable across pages.
func (r *mediaFileRepository) lyricsRowidCore(match string) SelectBuilder {
	return Select("media_file.rowid").
		From(r.tableName).
		Join(lyricsFtsTable+" ON "+lyricsFtsTable+".rowid = media_file.rowid AND "+lyricsFtsTable+" MATCH ?", match).
		OrderBy("bm25("+lyricsFtsTable+")", "media_file.rowid")
}

// applyLyricsLibraryFilter is applyLibraryFilter for the FTS join: it qualifies the user's
// accessible-library subquery with media_file, since a bare library_id is ambiguous once the FTS
// table is joined.
func (r *mediaFileRepository) applyLyricsLibraryFilter(ctx context.Context, sq SelectBuilder) SelectBuilder {
	user := loggedUser(ctx)
	if user.IsAdmin || user.ID == invalidUserId {
		return sq
	}
	if visible, err := r.visibleLibraryIDs(ctx); err == nil && r.userSeesAllLibraries(ctx, visible) {
		return sq
	}
	return sq.Where(Expr("media_file.library_id IN ("+
		"SELECT ul.library_id FROM user_library ul WHERE ul.user_id = ?)", user.ID))
}

// qualifyLyricsFilter rewrites the known unqualified column names callers pass (today only
// library_id, as used by search3's musicFolderId filter) onto media_file so they resolve against
// the base table rather than the joined FTS table. Other filters pass through unchanged.
func qualifyLyricsFilter(tableName SQL, filter Sqlizer) Sqlizer {
	if eq, ok := filter.(Eq); ok {
		qualified := Eq{}
		for col, val := range eq {
			if !strings.Contains(string(col), ".") {
				col = tableName + "." + col
			}
			qualified[col] = val
		}
		return qualified
	}
	return filter
}

// SearchLyrics returns tracks whose embedded lyrics match q, with an explainable snippet,
// honoring the logged-in user's library access. Returns nil when lyrics indexing is disabled or
// the query yields no usable FTS tokens, so callers can treat it as an empty contribution.
func (r *mediaFileRepository) SearchLyrics(ctx context.Context, q string, options ...model.QueryOptions) ([]model.LyricsSearchResult, error) {
	if !lyricsIndexEnabled() || containsCJK(q) {
		return nil, nil
	}
	var opts model.QueryOptions
	if len(options) > 0 {
		opts = options[0]
	}
	q = trimSearchQuery(q)
	if len(q) < 2 {
		return nil, nil
	}
	match := lyricsFtsMatch(q)
	if match == "" {
		return nil, nil
	}

	// Phase 1: ranked rowids under the shared search contract. Library access is inlined instead
	// of applyLibraryFilter because the FTS join makes a bare library_id column ambiguous.
	rowidQuery := r.lyricsRowidCore(match).Where(Eq{r.tableName + ".missing": false})
	if opts.Max > 0 {
		rowidQuery = rowidQuery.Limit(uint64(opts.Max))
	}
	if opts.Offset > 0 {
		rowidQuery = rowidQuery.Offset(uint64(opts.Offset))
	}
	rowidQuery = r.applyLyricsLibraryFilter(ctx, rowidQuery)
	if opts.Filters != nil {
		rowidQuery = rowidQuery.Where(qualifyLyricsFilter(r.tableName, opts.Filters))
	}
	rowids, err := sqlrun.Column[int64](ctx, r.db, rowidQuery)
	if err != nil {
		return nil, fmt.Errorf("searching lyrics %q: %w", q, err)
	}
	if len(rowids) == 0 {
		return nil, nil
	}

	// Phase 2a: one snippet per rowid, preserving the Phase 1 rank position.
	snippetQuery := Select("rowid", "snippet("+lyricsFtsTable+", 0, '[', ']', ' … ', "+
		Int(lyricsSnippetContext)+") AS snippet").
		From(lyricsFtsTable).
		Where(Expr(lyricsFtsTable+" MATCH ? AND rowid IN (?)", match, List(rowids)))
	snippetRows, err := sqlrun.All[[]struct {
		Rowid   int64  `db:"rowid"`
		Snippet string `db:"snippet"`
	}](ctx, r.db, snippetQuery)
	if err != nil {
		return nil, err
	}
	snippets := make(map[int64]string, len(snippetRows))
	for _, s := range snippetRows {
		snippets[s.Rowid] = s.Snippet
	}

	// Phase 2b: hydrate the tracks in one query, carrying rowid in the projection so the Phase 1
	// order can be restored without an extra lookup per track.
	type hydratedLyricsRow struct {
		dbMediaFile
		RowID int64 `db:"rowid"`
	}
	hydrated, err := sqlrun.All[[]hydratedLyricsRow](ctx, r.db,
		r.selectMediaFile(ctx).
			Column(Expr("media_file.rowid AS rowid")).
			Where(Eq{"media_file.rowid": rowids}))
	if err != nil {
		return nil, err
	}
	byRowid := make(map[int64]dbMediaFile, len(hydrated))
	for _, m := range hydrated {
		byRowid[m.RowID] = m.dbMediaFile
	}
	results := make([]model.LyricsSearchResult, 0, len(rowids))
	for _, rid := range rowids {
		m, ok := byRowid[rid]
		if !ok {
			continue
		}
		results = append(results, model.LyricsSearchResult{MediaFile: *m.MediaFile, Snippet: snippets[rid]})
	}
	return results, nil
}

// ReconcileLyricsIndex brings the optional lyrics index in sync with the media_file table.
// It runs once at startup and from the offline `search rebuild` command: a disabled feature
// leaves any stale index behind untouched, while enabling it (or an empty/drifted index)
// triggers a full rebuild from the structured lyrics column.
func (s *SQLStore) ReconcileLyricsIndex(ctx context.Context) error {
	if !lyricsIndexEnabled() {
		return s.Property().Put(ctx, LyricsFTSActiveKey, "0")
	}

	previouslyActive, err := s.Property().DefaultGet(ctx, LyricsFTSActiveKey, "0")
	if err != nil {
		return err
	}
	count, err := sqlrun.Value[int64](ctx, s.db, Expr("SELECT count(*) FROM "+lyricsFtsTable))
	if err != nil {
		return err
	}
	if previouslyActive == "1" && count > 0 {
		log.Debug(ctx, "Lyrics search index is up to date", "entries", count)
		return nil
	}

	log.Info(ctx, "Building lyrics search index from embedded lyrics")
	if err := s.RebuildLyricsIndex(ctx); err != nil {
		return err
	}
	return s.Property().Put(ctx, LyricsFTSActiveKey, "1")
}

// RebuildLyricsIndex drops every lyrics FTS entry and repopulates it from media_file. Rows
// without embedded lyrics are skipped.
func (s *SQLStore) RebuildLyricsIndex(ctx context.Context) error {
	return sqlrun.InTx(ctx, s.db, func(tx sqlrun.Runner) error {
		// A standalone FTS5 table clears through a regular DELETE.
		if _, err := sqlrun.Exec(ctx, tx, Expr("DELETE FROM "+lyricsFtsTable)); err != nil {
			return err
		}
		type lyricsRow struct {
			RowID  int64  `db:"rowid"`
			Lyrics string `db:"lyrics"`
		}
		// COALESCE: rows written before lyrics became a NOT NULL DEFAULT '' column still hold NULL.
		rows, err := sqlrun.All[[]lyricsRow](ctx, tx,
			Select("rowid", "COALESCE(lyrics, '') AS lyrics").From("media_file"))
		if err != nil {
			return err
		}
		var batch []lyricsRow
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			insert := Insert(lyricsFtsTable).Columns("rowid", lyricsFtsColumn)
			hasRows := false
			for _, row := range batch {
				text := model.MediaFile{Lyrics: row.Lyrics}.PlainLyrics()
				if text == "" {
					continue
				}
				insert = insert.Values(row.RowID, text)
				hasRows = true
			}
			batch = batch[:0]
			if !hasRows {
				return nil
			}
			_, err := sqlrun.Exec(ctx, tx, insert)
			return err
		}
		for _, row := range rows {
			batch = append(batch, row)
			if len(batch) >= lyricsFtsRebuildBatch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		return flush()
	})
}
