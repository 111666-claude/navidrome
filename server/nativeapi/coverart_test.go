package nativeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/core/auth"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/server"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cover Art Batch Endpoint", func() {
	var (
		ctx        context.Context
		ds         model.DataStore
		router     http.Handler
		restricted model.User
		admin      model.User
	)

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		conf.Update(func(c *conf.Options) { c.EnableSharing = false })
		ds = persistence.New(db.Db())
		auth.Init(ctx, ds)
		router = server.JWTVerifier(newTestRouter(ds, nil, nil, nil))

		admin = model.User{ID: "cover-admin", UserName: "cover-admin", IsAdmin: true, NewPassword: "pw"}
		restricted = model.User{ID: "cover-user", UserName: "cover-user", IsAdmin: false, NewPassword: "pw"}
		putUsers(ctx, ds, &admin, &restricted)

		lib2Path := GinkgoT().TempDir()
		persistencetest.SetLibraries(ctx, ds, GinkgoT().TempDir(), lib2Path)
		Expect(ds.User().SetUserLibraries(ctx, restricted.ID, []int{model.DefaultLibraryID})).To(Succeed())
	})

	seedTrack := func(id string, lib int, albumID string) {
		GinkgoHelper()
		persistencetest.PutMediaFiles(ctx, ds, model.MediaFile{
			ID: id, LibraryID: lib, AlbumID: albumID, Path: id + ".mp3",
		})
	}

	call := func(user model.User, payload map[string]any) *httptest.ResponseRecorder {
		GinkgoHelper()
		body, err := json.Marshal(payload)
		Expect(err).ToNot(HaveOccurred())
		token, err := auth.CreateToken(&user)
		Expect(err).ToNot(HaveOccurred())
		req := createAuthenticatedRequest("POST", "/coverart/batch", bytes.NewBuffer(body), token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	decode := func(w *httptest.ResponseRecorder) []artwork.BatchCoverArtItem {
		GinkgoHelper()
		var items []artwork.BatchCoverArtItem
		Expect(json.Unmarshal(w.Body.Bytes(), &items)).To(Succeed())
		return items
	}

	It("requires authentication", func() {
		req := httptest.NewRequestWithContext(ctx, "POST", "/coverart/batch", bytes.NewBufferString(`{"ids":["x"]}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		Expect(w.Code).To(Equal(http.StatusUnauthorized))
	})

	It("resolves a mixed batch in input order with per-item opaque errors", func() {
		// Two tracks in library 1 sharing one album, and one track hidden in library 2.
		seedTrack("lib1-a", model.DefaultLibraryID, "shared-album")
		seedTrack("lib1-b", model.DefaultLibraryID, "shared-album")
		seedTrack("lib2-c", 2, "secret-album")

		w := call(restricted, map[string]any{
			"ids":    []string{"lib1-a", "ghost-id", "lib2-c", "lib1-b"},
			"size":   300,
			"square": true,
		})
		Expect(w.Code).To(Equal(http.StatusOK))

		items := decode(w)
		Expect(items).To(HaveLen(4))
		Expect(items[0].ID).To(Equal("lib1-a"))
		Expect(items[0].Error).To(BeEmpty())
		Expect(items[0].URL).To(ContainSubstring("size=300"))
		Expect(items[0].URL).To(ContainSubstring("square=true"))

		Expect(items[1].ID).To(Equal("ghost-id"))
		Expect(items[1].Error).To(Equal("not_found"))
		Expect(items[2].ID).To(Equal("lib2-c"))
		Expect(items[2].Error).To(Equal("not_found"), "a no-access ID must look identical to an unknown one")

		Expect(items[3].ID).To(Equal("lib1-b"))
		Expect(items[3].CoverArtID).To(Equal(items[0].CoverArtID), "shared album cover identity")
		Expect(items[3].URL).To(Equal(items[0].URL), "shared album cover signed once")
	})

	It("returns a signed URL whose token decodes back to the cover identity", func() {
		seedTrack("lib1-a", model.DefaultLibraryID, "roundtrip-album")

		w := call(restricted, map[string]any{"ids": []string{"lib1-a"}, "size": 100})
		Expect(w.Code).To(Equal(http.StatusOK))
		items := decode(w)
		Expect(items).To(HaveLen(1))

		parsed, err := url.Parse(items[0].URL)
		Expect(err).ToNot(HaveOccurred())
		token := path.Base(parsed.Path)
		claims, err := auth.ValidatePublic(token)
		Expect(err).ToNot(HaveOccurred())
		artID, err := model.ParseArtworkID(claims.ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(artID.String()).To(Equal(items[0].CoverArtID))
	})

	It("lets an admin resolve tracks in every library", func() {
		seedTrack("lib1-a", model.DefaultLibraryID, "album-1")
		seedTrack("lib2-c", 2, "album-2")

		w := call(admin, map[string]any{"ids": []string{"lib1-a", "lib2-c"}})
		Expect(w.Code).To(Equal(http.StatusOK))
		items := decode(w)
		Expect(items).To(HaveLen(2))
		Expect(items[0].Error).To(BeEmpty())
		Expect(items[1].Error).To(BeEmpty())
	})

	It("rejects an empty id list", func() {
		w := call(restricted, map[string]any{"ids": []string{}})
		Expect(w.Code).To(Equal(http.StatusBadRequest))
	})

	It("rejects more than the cap", func() {
		ids := make([]string, artwork.MaxBatchCoverArtIDs+1)
		for i := range ids {
			ids[i] = "song"
		}
		w := call(restricted, map[string]any{"ids": ids})
		Expect(w.Code).To(Equal(http.StatusBadRequest))
	})

	It("accepts exactly the cap", func() {
		ids := make([]string, artwork.MaxBatchCoverArtIDs)
		for i := range ids {
			ids[i] = "unknown"
		}
		w := call(restricted, map[string]any{"ids": ids})
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(decode(w)).To(HaveLen(artwork.MaxBatchCoverArtIDs))
	})

	It("rejects an out-of-range size", func() {
		w := call(restricted, map[string]any{"ids": []string{"lib1-a"}, "size": artwork.MaxBatchCoverArtSize + 1})
		Expect(w.Code).To(Equal(http.StatusBadRequest))
	})

	It("rejects malformed JSON", func() {
		token, err := auth.CreateToken(&restricted)
		Expect(err).ToNot(HaveOccurred())
		req := createAuthenticatedRequest("POST", "/coverart/batch", bytes.NewBufferString("{not json"), token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		Expect(w.Code).To(Equal(http.StatusBadRequest))
	})
})
