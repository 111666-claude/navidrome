package persistence

import (
	"context"
	"encoding/json"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/db/sqlrun"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// lyricsJSON builds the structured lyrics column value used by the scanner for one text track.
func lyricsJSON(lines ...string) string {
	ll := model.LyricList{{Lang: "xxx", Synced: false}}
	for _, line := range lines {
		ll[0].Line = append(ll[0].Line, model.Line{Value: line})
	}
	raw, err := json.Marshal(ll)
	Expect(err).ToNot(HaveOccurred())
	return string(raw)
}

var _ = Describe("Lyrics FTS search", func() {
	var (
		ctx context.Context
		mr  model.MediaFileRepository
	)

	BeforeEach(func() {
		conf.Update(func(c *conf.Options) { c.Search.Lyrics = true })
		ctx = request.WithUser(log.NewContext(GinkgoT().Context()), adminUser)
		mr = NewMediaFileRepository(testDB())

		DeferCleanup(func() {
			_, err := sqlrun.Exec(ctx, testDB(), sqlb.Expr("DELETE FROM media_file WHERE id LIKE 'lyrics-fts-%'"))
			Expect(err).ToNot(HaveOccurred())
		})
	})

	// putTrack inserts a track with embedded lyrics directly through the repository, exercising
	// the same write path the scanner uses.
	putTrack := func(id string, libraryID int, title, lyrics string) model.MediaFile {
		track := mf(model.MediaFile{
			ID: id, Title: title, Artist: "Lyrics Artist", Album: "Lyrics Album",
			Path: p("lyrics/" + id + ".mp3"), Lyrics: lyrics,
		})
		// mf() defaults LibraryID to 1; set it after construction so second-library tracks land there.
		track.LibraryID = libraryID
		Expect(mr.Put(ctx, &track)).To(Succeed())
		return track
	}

	Describe("incremental indexing", func() {
		It("finds a newly scanned track through its lyrics and explains the hit with a snippet", func() {
			putTrack("lyrics-fts-new", 1, "Unrelated Title",
				lyricsJSON("the distinctive quokka jumps quietly"))

			results, err := mr.SearchLyrics(ctx, "quokka", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-new"))
			Expect(results[0].Snippet).To(ContainSubstring("quokka"))
			Expect(results[0].Snippet).To(ContainSubstring("["))
		})

		It("does not index tracks without embedded lyrics", func() {
			putTrack("lyrics-fts-empty", 1, "No Lyrics Here", "[]")

			results, err := mr.SearchLyrics(ctx, "quokka", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(BeEmpty())
		})
	})

	Describe("word order", func() {
		BeforeEach(func() {
			putTrack("lyrics-fts-order", 1, "Order Song",
				lyricsJSON("scar tissue that I wished you disclosed"))
		})

		It("matches the phrase in its original order", func() {
			results, err := mr.SearchLyrics(ctx, "scar tissue", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-order"))
		})

		It("still matches when the words arrive in a different order (AND semantics)", func() {
			results, err := mr.SearchLyrics(ctx, "tissue scar", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-order"))
		})

		It("returns nothing when a required word is absent", func() {
			results, err := mr.SearchLyrics(ctx, "scar nonexistent", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(BeEmpty())
		})
	})

	Describe("lyrics updates", func() {
		It("replaces the index entry when lyrics change", func() {
			track := putTrack("lyrics-fts-update", 1, "Evolving Song",
				lyricsJSON("the old wording stays here"))

			results, err := mr.SearchLyrics(ctx, "wording", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))

			track.Lyrics = lyricsJSON("a brand new phrasing appears")
			Expect(mr.Put(ctx, &track)).To(Succeed())

			results, err = mr.SearchLyrics(ctx, "wording", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(BeEmpty(), "the old lyric line must leave the index")

			results, err = mr.SearchLyrics(ctx, "phrasing", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-update"))
		})

		It("removes the entry when updated lyrics become empty", func() {
			track := putTrack("lyrics-fts-cleared", 1, "Cleared Song",
				lyricsJSON("temporary memorable sentence"))
			track.Lyrics = "[]"
			Expect(mr.Put(ctx, &track)).To(Succeed())

			results, err := mr.SearchLyrics(ctx, "memorable", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(BeEmpty())
		})
	})

	Describe("deletion cleanup", func() {
		It("drops the index entry when the track is deleted", func() {
			track := putTrack("lyrics-fts-delete", 1, "Doomed Song",
				lyricsJSON("a vanishing walrus chorus"))
			rowID, err := sqlrun.Value[int64](ctx, testDB(),
				sqlb.Expr("SELECT rowid FROM media_file WHERE id = ?", track.ID))
			Expect(err).ToNot(HaveOccurred())

			Expect(mr.Delete(ctx, "lyrics-fts-delete")).To(Succeed())

			results, err := mr.SearchLyrics(ctx, "walrus", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(BeEmpty())

			// Assert the specific entry is gone rather than the table being empty: other specs in
			// the same process may legitimately hold their own lyrics index rows.
			count, err := sqlrun.Value[int64](ctx, testDB(),
				sqlb.Expr("SELECT count(*) FROM "+lyricsFtsTable+" WHERE rowid = ?", rowID))
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(BeZero(), "no orphan lyrics index row may remain for the deleted track")
		})
	})

	Describe("library access", func() {
		// loadRestrictedUser re-reads the user so its Libraries field reflects the grants written
		// by restrictedFixture; the in-memory struct returned by the fixture holds no libraries.
		loadRestrictedUser := func(user model.User) model.User {
			loaded, err := NewUserRepository(testDB()).Get(ctx, user.ID)
			Expect(err).ToNot(HaveOccurred())
			return *loaded
		}
		It("hits the same lyric line in two libraries for an admin, but only the granted library for a restricted user", func() {
			_, otherLib, restrictedUser := restrictedFixture("lyrics-two-libs")
			restrictedUser = loadRestrictedUser(restrictedUser)
			sharedLine := "the identical lighthouse sentence appears twice"
			putTrack("lyrics-fts-lib1", 1, "Library One Song", lyricsJSON(sharedLine))
			putTrack("lyrics-fts-lib2", otherLib.ID, "Library Two Song", lyricsJSON(sharedLine))

			adminResults, err := mr.SearchLyrics(ctx, "lighthouse", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(adminResults).To(HaveLen(2))

			userCtx := request.WithUser(log.NewContext(GinkgoT().Context()), restrictedUser)
			userResults, err := mr.SearchLyrics(userCtx, "lighthouse", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(userResults).To(HaveLen(1))
			Expect(userResults[0].MediaFile.ID).To(Equal("lyrics-fts-lib1"))
		})

		It("applies the musicFolderId-style library filter", func() {
			_, otherLib, _ := restrictedFixture("lyrics-lib-filter")
			putTrack("lyrics-fts-f1", 1, "Filter One", lyricsJSON("filterable lantern text"))
			putTrack("lyrics-fts-f2", otherLib.ID, "Filter Two", lyricsJSON("filterable lantern text"))

			results, err := mr.SearchLyrics(ctx, "lantern",
				model.QueryOptions{Max: 10, Filters: sqlb.Eq{"library_id": []int{otherLib.ID}}})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-f2"))

			// The same filter scoped to library 1 returns only its track.
			results, err = mr.SearchLyrics(ctx, "lantern",
				model.QueryOptions{Max: 10, Filters: sqlb.Eq{"library_id": []int{1}}})
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].MediaFile.ID).To(Equal("lyrics-fts-f1"))
		})
	})

	Describe("stable ranking", func() {
		It("orders by BM25 relevance with a deterministic rowid tiebreaker", func() {
			// The rare word repeats in the first song, giving it a stronger BM25 score.
			putTrack("lyrics-fts-rank-strong", 1, "Strong",
				lyricsJSON("xylophone xylophone xylophone over common words"))
			putTrack("lyrics-fts-rank-weak", 1, "Weak",
				lyricsJSON("xylophone somewhere among many many common words"))

			first, err := mr.SearchLyrics(ctx, "xylophone", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(first).To(HaveLen(2))
			Expect(first[0].MediaFile.ID).To(Equal("lyrics-fts-rank-strong"))

			// Repeating the query must return the same order — no random tiebreaking.
			second, err := mr.SearchLyrics(ctx, "xylophone", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(second).To(HaveLen(2))
			Expect(second[0].MediaFile.ID).To(Equal(first[0].MediaFile.ID))
			Expect(second[1].MediaFile.ID).To(Equal(first[1].MediaFile.ID))
		})

		It("paginates deterministically", func() {
			for _, id := range []string{"lyrics-fts-page-1", "lyrics-fts-page-2", "lyrics-fts-page-3"} {
				putTrack(id, 1, id, lyricsJSON("paginatable zebra crossing"))
			}
			page1, err := mr.SearchLyrics(ctx, "zebra", model.QueryOptions{Max: 2, Offset: 0})
			Expect(err).ToNot(HaveOccurred())
			Expect(page1).To(HaveLen(2))
			page2, err := mr.SearchLyrics(ctx, "zebra", model.QueryOptions{Max: 2, Offset: 2})
			Expect(err).ToNot(HaveOccurred())
			Expect(page2).To(HaveLen(1))
			Expect(page2[0].MediaFile.ID).ToNot(Equal(page1[0].MediaFile.ID))
			Expect(page2[0].MediaFile.ID).ToNot(Equal(page1[1].MediaFile.ID))
		})
	})

	Describe("disabled mode", func() {
		It("leaves ordinary search unchanged and reports no lyrics hits", func() {
			conf.Update(func(c *conf.Options) { c.Search.Lyrics = false })
			putTrack("lyrics-fts-disabled", 1, "Ordinary Title",
				lyricsJSON("an indexed looking unicorn phrase"))

			// Lyrics-only term: ordinary title/album/artist search must not surface it.
			ordinary, err := mr.Search(ctx, "unicorn", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(ordinary).To(BeEmpty())

			lyricsOnly, err := mr.SearchLyrics(ctx, "unicorn", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(lyricsOnly).To(BeNil())

			// Metadata search still works exactly as before.
			meta, err := mr.Search(ctx, "Ordinary Title", model.QueryOptions{Max: 10})
			Expect(err).ToNot(HaveOccurred())
			Expect(meta).To(HaveLen(1))
			Expect(meta[0].ID).To(Equal("lyrics-fts-disabled"))
		})
	})
})

var _ = Describe("Lyrics index reconciliation", func() {
	var ctx context.Context

	BeforeEach(func() {
		conf.Update(func(c *conf.Options) { c.Search.Lyrics = true })
		ctx = request.WithUser(log.NewContext(GinkgoT().Context()), adminUser)
		DeferCleanup(func() {
			_, err := sqlrun.Exec(ctx, testDB(), sqlb.Expr("DELETE FROM media_file WHERE id LIKE 'lyrics-rebuild-%'"))
			Expect(err).ToNot(HaveOccurred())
		})
	})

	It("rebuilds the whole index from the media_file table", func() {
		store := New(testDB()).(*SQLStore)
		mr := NewMediaFileRepository(testDB())
		track := mf(model.MediaFile{
			ID: "lyrics-rebuild-1", Title: "Rebuild Me", Artist: "Rebuild Artist",
			Album: "Rebuild Album", LibraryID: 1, Path: p("lyrics/rebuild.mp3"),
			Lyrics: lyricsJSON("rebuildable kangaroo narrative"),
		})
		Expect(mr.Put(ctx, &track)).To(Succeed())

		// Simulate a lost/drifted index, e.g. after a baseline restore or manual deletion.
		_, err := sqlrun.Exec(ctx, testDB(), sqlb.Expr("DELETE FROM "+lyricsFtsTable))
		Expect(err).ToNot(HaveOccurred())

		Expect(store.RebuildLyricsIndex(ctx)).To(Succeed())

		results, err := mr.SearchLyrics(ctx, "kangaroo", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(1))
		Expect(results[0].MediaFile.ID).To(Equal("lyrics-rebuild-1"))
	})

	It("reconciles an empty index on first enablement and records its active state", func() {
		store := New(testDB()).(*SQLStore)
		mr := NewMediaFileRepository(testDB())
		putViaRepo := func(id string) {
			track := mf(model.MediaFile{
				ID: id, Title: "Reconcile " + id, Artist: "Reconcile Artist",
				Album: "Reconcile Album", LibraryID: 1, Path: p("lyrics/" + id + ".mp3"),
				Lyrics: lyricsJSON("hedgehog reconciliation marker"),
			})
			Expect(mr.Put(ctx, &track)).To(Succeed())
		}
		putViaRepo("lyrics-rebuild-2")

		Expect(store.Property().Put(ctx, LyricsFTSActiveKey, "0")).To(Succeed())
		_, err := sqlrun.Exec(ctx, testDB(), sqlb.Expr("DELETE FROM "+lyricsFtsTable))
		Expect(err).ToNot(HaveOccurred())

		Expect(store.ReconcileLyricsIndex(ctx)).To(Succeed())

		state, err := store.Property().DefaultGet(ctx, LyricsFTSActiveKey, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(state).To(Equal("1"))
		results, err := mr.SearchLyrics(ctx, "hedgehog", model.QueryOptions{Max: 10})
		Expect(err).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(1))
	})
})
