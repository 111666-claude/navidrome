package model

import "context"

// LyricsSearchIndexMaintainer is implemented by the DataStore when it supports the optional
// lyrics full-text index. Callers type-assert on it so repositories that lack the index stay
// valid implementations of DataStore.
type LyricsSearchIndexMaintainer interface {
	// ReconcileLyricsIndex synchronizes the lyrics index with the media_file table at startup,
	// rebuilding it when the feature was just enabled or the index is empty/drifted.
	ReconcileLyricsIndex(ctx context.Context) error
	// RebuildLyricsIndex unconditionally repopulates the lyrics index, used by the offline
	// `search rebuild` maintenance command.
	RebuildLyricsIndex(ctx context.Context) error
}
