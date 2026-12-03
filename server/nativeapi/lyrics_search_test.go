package nativeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/auth"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/server"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Lyrics Search Endpoint", func() {
	var (
		router http.Handler
		token  string
		ds     model.DataStore
	)

	BeforeEach(func() {
		conf.Update(func(c *conf.Options) {
			c.SessionTimeout = time.Minute
			c.EnableSharing = false
			c.Search.Lyrics = true
		})

		ctx := GinkgoT().Context()
		ds = persistence.New(db.Db())
		auth.Init(ctx, ds)

		user := model.User{ID: "lyrics-user", UserName: "lyrics-user", NewPassword: "pass"}
		putUsers(ctx, ds, &user)
		var err error
		token, err = auth.CreateToken(&user)
		Expect(err).ToNot(HaveOccurred())

		Expect(ds.MediaFile().Put(ctx, &model.MediaFile{
			ID: "lyr-song-1", LibraryID: 1, Path: "lyr1.mp3", Title: "Unrelated Title",
			Lyrics: `[{"lang":"xxx","line":[{"value":"the mighty walrus sings"}],"synced":false}]`,
		})).To(Succeed())
		Expect(ds.MediaFile().Put(ctx, &model.MediaFile{
			ID: "lyr-song-2", LibraryID: 1, Path: "lyr2.mp3", Title: "Other Title",
			Lyrics: `[{"lang":"xxx","line":[{"value":"walrus sounds again"}],"synced":false}]`,
		})).To(Succeed())
		Expect(ds.(model.LyricsSearchIndexMaintainer).RebuildLyricsIndex(ctx)).To(Succeed())

		router = server.JWTVerifier(newTestRouter(ds, nil, nil, nil))
	})

	It("returns matching tracks with an explainable snippet", func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, createAuthenticatedRequest(http.MethodGet, "/searchLyrics?query=walrus&songCount=10", &bytes.Buffer{}, token))
		Expect(w.Code).To(Equal(http.StatusOK), w.Body.String())

		var payload struct {
			Query string                     `json:"query"`
			Data  []model.LyricsSearchResult `json:"data"`
		}
		Expect(json.Unmarshal(w.Body.Bytes(), &payload)).To(Succeed())
		Expect(payload.Query).To(Equal("walrus"))
		Expect(payload.Data).To(HaveLen(2))
		for _, hit := range payload.Data {
			Expect(hit.Snippet).To(ContainSubstring("walrus"))
		}
	})

	It("rejects a request without a query", func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, createAuthenticatedRequest(http.MethodGet, "/searchLyrics", &bytes.Buffer{}, token))
		Expect(w.Code).To(Equal(http.StatusBadRequest))
	})

	It("returns an empty list when nothing matches", func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, createAuthenticatedRequest(http.MethodGet, "/searchLyrics?query=nonexistentword", &bytes.Buffer{}, token))
		Expect(w.Code).To(Equal(http.StatusOK), w.Body.String())
		var payload struct {
			Data []model.LyricsSearchResult `json:"data"`
		}
		Expect(json.Unmarshal(w.Body.Bytes(), &payload)).To(Succeed())
		Expect(payload.Data).To(BeEmpty())
	})

	It("is not registered while the feature is disabled", func() {
		conf.Update(func(c *conf.Options) { c.Search.Lyrics = false })
		router = server.JWTVerifier(newTestRouter(ds, nil, nil, nil))

		w := httptest.NewRecorder()
		router.ServeHTTP(w, createAuthenticatedRequest(http.MethodGet, "/searchLyrics?query=walrus", &bytes.Buffer{}, token))
		Expect(w.Code).To(Equal(http.StatusNotFound))
	})
})
