package scanner_test

import (
	"context"
	"testing/fstest"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/core/metrics"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/core/storage/storagetest"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/db/sqlrun"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/scanner"
	"github.com/navidrome/navidrome/server/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// This suite exercises the full scanner -> repository -> lyrics FTS pipeline, including lyric
// edits and delete cleanup. The persistence suite covers the two-library permission matrix.
var _ = Describe("Scanner - Lyrics Search Index", func() {
	const (
		track1 = "Artist/Album/01 - First Song.mp3"
		track2 = "Artist/Album/02 - Second Song.mp3"
	)

	var (
		ctx  context.Context
		ds   model.DataStore
		s    model.Scanner
		fsys storagetest.FakeFS
	)

	BeforeEach(func() {
		conf.Update(func(c *conf.Options) {
			c.DevExternalScanner = false
			c.Search.Lyrics = true
		})

		ctx = request.WithUser(GinkgoT().Context(), model.User{ID: "123", IsAdmin: true})
		ds = persistence.New(db.Db())

		admin := model.User{ID: "123", UserName: "admin", IsAdmin: true, NewPassword: "password"}
		Expect(ds.User().Put(ctx, &admin)).To(Succeed())
		persistencetest.SetLibraries(ctx, ds, "fake:///music")

		s = scanner.New(ctx, ds, events.NoopBroker(),
			playlists.NewPlaylists(ds, artwork.NewUploader(ds)), metrics.NewNoopInstance())

		// A baseline restore empties the application-maintained lyrics table; start every spec
		// from a clean index so the scan's own upserts are what is under test.
		Expect(ds.(model.LyricsSearchIndexMaintainer).RebuildLyricsIndex(ctx)).To(Succeed())

		fsys = createFS(fstest.MapFS{
			track1: storagetest.MP3(storagetest.Track(1, "First Song",
				map[string]any{"album": "Album", "albumartist": "Artist", "artist": "Artist",
					"lyrics": "the golden lighthouse guides every wandering ship"})),
			track2: storagetest.MP3(storagetest.Track(2, "Second Song",
				map[string]any{"album": "Album", "albumartist": "Artist", "artist": "Artist",
					"lyrics": "a completely different sentence about nothing"})),
		})
	})

	searchLyrics := func(q string) []model.LyricsSearchResult {
		GinkgoHelper()
		results, err := ds.MediaFile().SearchLyrics(ctx, q, model.QueryOptions{Max: 50})
		Expect(err).ToNot(HaveOccurred())
		return results
	}

	It("indexes lyrics during the scan and keeps them searchable across word orders", func() {
		_, err := s.ScanAll(ctx, true)
		Expect(err).ToNot(HaveOccurred())

		Expect(searchLyrics("lighthouse")).To(HaveLen(1))
		// Same words, different order must still match under FTS AND semantics.
		Expect(searchLyrics("wandering lighthouse")).To(HaveLen(1))
		Expect(searchLyrics("lighthouse unrelatedword")).To(BeEmpty())
	})

	It("updates the index when a scan discovers changed lyrics", func() {
		_, err := s.ScanAll(ctx, true)
		Expect(err).ToNot(HaveOccurred())
		Expect(searchLyrics("lighthouse")).To(HaveLen(1))

		fsys.UpdateTags(track1, map[string]any{"lyrics": "now the lighthouse text is entirely replaced"})
		_, err = s.ScanAll(ctx, false)
		Expect(err).ToNot(HaveOccurred())

		// Old wording is gone, new wording is indexed, and no duplicate entry exists.
		Expect(searchLyrics("wandering")).To(BeEmpty())
		results := searchLyrics("entirely")
		Expect(results).To(HaveLen(1))
		Expect(results[0].Snippet).To(ContainSubstring("entirely"))

		indexedRows, err := sqlrun.Value[int64](ctx, db.Db(),
			sqlb.Expr("SELECT count(*) FROM media_file_lyrics_fts"))
		Expect(err).ToNot(HaveOccurred())
		Expect(indexedRows).To(Equal(int64(2)), "one index row per track with lyrics, never duplicates")
	})

	It("removes the index entry when the track file is deleted and purged", func() {
		_, err := s.ScanAll(ctx, true)
		Expect(err).ToNot(HaveOccurred())
		Expect(searchLyrics("lighthouse")).To(HaveLen(1))

		fsys.Remove(track1)
		_, err = s.ScanAll(ctx, false)
		Expect(err).ToNot(HaveOccurred())

		// The scanner marks the file missing; purge it through the same repository delete path
		// the UI maintenance endpoint uses.
		missing, err := ds.MediaFile().GetAll(ctx, model.QueryOptions{Filters: sqlb.Eq{"missing": true}})
		Expect(err).ToNot(HaveOccurred())
		Expect(missing).To(HaveLen(1))
		_, err = ds.MediaFile().DeleteAllMissing(ctx)
		Expect(err).ToNot(HaveOccurred())

		Expect(searchLyrics("lighthouse")).To(BeEmpty())
		// The surviving track's index entry must remain intact.
		Expect(searchLyrics("sentence")).To(HaveLen(1))
	})
})
