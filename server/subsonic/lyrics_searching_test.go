package subsonic

import (
	"context"
	"net/url"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/auth"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/server/subsonic/responses"
	"github.com/navidrome/navidrome/utils/slice"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func lyricsTrack(id, line string) model.MediaFile {
	return model.MediaFile{
		ID:        id,
		Title:     "Unrelated Title " + id,
		Artist:    "Some Artist",
		Album:     "Some Album",
		LibraryID: 1,
		Path:      id + ".mp3",
		Lyrics:    `[{"lang":"xxx","line":[{"value":"` + line + `"}],"synced":false}]`,
	}
}

var _ = Describe("mergeLyricsHits", func() {
	mf := func(id string) model.MediaFile { return model.MediaFile{ID: id} }
	hit := func(id string) model.LyricsSearchResult {
		return model.LyricsSearchResult{MediaFile: mf(id), Snippet: "[" + id + "]"}
	}

	It("keeps metadata matches ahead of lyrics-only matches", func() {
		merged := mergeLyricsHits(model.MediaFiles{mf("meta-1"), mf("meta-2")},
			[]model.LyricsSearchResult{hit("lyric-1"), hit("lyric-2")}, 10)
		Expect(merged).To(HaveLen(4))
		Expect(merged[0].ID).To(Equal("meta-1"))
		Expect(merged[1].ID).To(Equal("meta-2"))
		Expect(merged[2].ID).To(Equal("lyric-1"))
		Expect(merged[3].ID).To(Equal("lyric-2"))
	})

	It("deduplicates a track matched by both metadata and lyrics, keeping the metadata position", func() {
		merged := mergeLyricsHits(model.MediaFiles{mf("shared"), mf("meta-2")},
			[]model.LyricsSearchResult{hit("shared"), hit("lyric-2")}, 10)
		Expect(merged).To(HaveLen(3))
		Expect(merged[0].ID).To(Equal("shared"))
		Expect(merged[1].ID).To(Equal("meta-2"))
		Expect(merged[2].ID).To(Equal("lyric-2"))
	})

	It("truncates to the requested page size", func() {
		merged := mergeLyricsHits(model.MediaFiles{mf("meta-1")},
			[]model.LyricsSearchResult{hit("lyric-1"), hit("lyric-2"), hit("lyric-3")}, 2)
		Expect(merged).To(HaveLen(2))
		Expect(merged[0].ID).To(Equal("meta-1"))
		Expect(merged[1].ID).To(Equal("lyric-1"))
	})

	It("returns the metadata results unchanged when there are no lyrics hits", func() {
		merged := mergeLyricsHits(model.MediaFiles{mf("meta-1")}, nil, 10)
		Expect(merged).To(HaveLen(1))
		Expect(merged[0].ID).To(Equal("meta-1"))
	})
})

var _ = Describe("Search3 with lyrics index", func() {
	var (
		ctx    context.Context
		ds     model.DataStore
		router *Router
	)

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		ds = persistence.New(db.Db())
		auth.Init(ctx, ds)
		router = New(ds, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		conf.Update(func(c *conf.Options) { c.Search.Lyrics = true })
		persistencetest.PutMediaFiles(ctx, ds,
			lyricsTrack("lyr-a", "the purple quokka dances nightly"),
			lyricsTrack("lyr-b", "another quokka appears at dawn"),
			lyricsTrack("lyr-c", "totally different words here"),
		)
		// The baseline restore empties the application-maintained lyrics table; rebuild it.
		maintainer, ok := ds.(model.LyricsSearchIndexMaintainer)
		Expect(ok).To(BeTrue())
		Expect(maintainer.RebuildLyricsIndex(ctx)).To(Succeed())
	})

	It("returns tracks found only through their lyrics", func() {
		r := newGetRequest("query=quokka&songCount=10")
		resp, err := router.Search3(r)
		Expect(err).ToNot(HaveOccurred())
		ids := songIDs(resp)
		Expect(ids).To(ConsistOf("lyr-a", "lyr-b"))
	})

	It("matches regardless of word order (AND semantics)", func() {
		r := newGetRequest("query="+url.QueryEscape("dances quokka"), "songCount=10")
		resp, err := router.Search3(r)
		Expect(err).ToNot(HaveOccurred())
		Expect(songIDs(resp)).To(ConsistOf("lyr-a"))
	})

	It("does not return tracks whose lyrics lack every query word", func() {
		r := newGetRequest("query="+url.QueryEscape("quokka nonexistent"), "songCount=10")
		resp, err := router.Search3(r)
		Expect(err).ToNot(HaveOccurred())
		Expect(songIDs(resp)).To(BeEmpty())
	})

	It("honors songCount across the merged metadata and lyrics results", func() {
		r := newGetRequest("query=quokka&songCount=1")
		resp, err := router.Search3(r)
		Expect(err).ToNot(HaveOccurred())
		Expect(resp.SearchResult3.Song).To(HaveLen(1))
	})

	It("leaves search unchanged when lyrics indexing is disabled", func() {
		conf.Update(func(c *conf.Options) { c.Search.Lyrics = false })
		r := newGetRequest("query=quokka&songCount=10")
		resp, err := router.Search3(r)
		Expect(err).ToNot(HaveOccurred())
		Expect(songIDs(resp)).To(BeEmpty(), "lyrics-only terms must not match while the index is disabled")
	})
})

func songIDs(resp *responses.Subsonic) []string {
	return slice.Map(resp.SearchResult3.Song, func(s responses.Child) string { return s.Id })
}
