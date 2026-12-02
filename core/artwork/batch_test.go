package artwork

import (
	"context"
	"errors"
	"strconv"
	"sync"

	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var errBatchAssertion = errors.New("concurrent batch assertion failed")

// signedCall records one URL-builder invocation, so a spec can prove the same base image was
// resolved once without depending on the token format.
type signedCall struct {
	artID  string
	size   int
	square bool
}

func newCountingURLBuilder() (CoverArtURLBuilder, *[]signedCall, *sync.Mutex) {
	var mu sync.Mutex
	var calls []signedCall
	build := func(_ context.Context, artID model.ArtworkID, size int, square bool) string {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, signedCall{artID: artID.String(), size: size, square: square})
		return "https://img.example/" + artID.String() + "?size=" + strconv.Itoa(size) + "&square=" + strconv.FormatBool(square)
	}
	return build, &calls, &mu
}

var _ = Describe("BatchCoverArt", func() {
	var (
		ctx      context.Context
		ds       model.DataStore
		svc      BatchCoverArt
		calls    *[]signedCall
		callsMu  *sync.Mutex
		buildURL CoverArtURLBuilder
	)

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		ds = newTestDS(ctx)
		buildURL, calls, callsMu = newCountingURLBuilder()
		svc = NewBatchCoverArtWithURLBuilder(ds, buildURL)
	})

	// seedTrack stores a track in the given library, on albumID; no album row is needed because
	// CoverArtID only reads columns on the media file.
	seedTrack := func(id string, lib int, albumID string, hasCover bool) {
		GinkgoHelper()
		persistencetest.PutMediaFiles(ctx, ds, model.MediaFile{
			ID: id, LibraryID: lib, AlbumID: albumID, Path: id + ".mp3",
			HasCoverArt: hasCover,
		})
	}

	// seedAlbumHash gives an album a settled artwork state, so its tracks' hydrated ImageHash
	// matches the hash the worker would write after resolving the album cover.
	seedAlbumHash := func(albumID, hash string) {
		GinkgoHelper()
		Expect(ds.Artwork().PutItemArtwork(ctx, &model.ItemArtwork{
			ItemKind: model.KindAlbumArtwork.Prefix(), ItemID: albumID,
			ImageType: model.ImageTypePrimary, Hash: hash, Source: "folder",
		})).To(Succeed())
	}

	callCount := func() int {
		callsMu.Lock()
		defer callsMu.Unlock()
		return len(*calls)
	}

	Describe("Resolve", func() {
		It("answers in input order, including unknown positions", func() {
			seedAlbumHash("album-1", "1111111111111111")
			seedAlbumHash("album-2", "2222222222222222")
			seedTrack("song-1", model.DefaultLibraryID, "album-1", false)
			seedTrack("song-2", model.DefaultLibraryID, "album-2", false)

			items, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"song-2", "missing", "song-1"}, Size: 300})
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(HaveLen(3))
			Expect(items[0].ID).To(Equal("song-2"))
			Expect(items[0].CoverArtID).To(Equal("al-album-2_2222222222222222"))
			Expect(items[0].Error).To(BeEmpty())
			Expect(items[1].ID).To(Equal("missing"))
			Expect(items[1].Error).To(Equal("not_found"))
			Expect(items[1].URL).To(BeEmpty())
			Expect(items[2].ID).To(Equal("song-1"))
			Expect(items[2].CoverArtID).To(Equal("al-album-1_1111111111111111"))
			Expect(items[2].Error).To(BeEmpty())
		})

		It("signs one URL per distinct base image, not per input position", func() {
			// Four tracks on one album: all fall back to the same album cover.
			seedAlbumHash("shared-album", "aabb111122223333")
			for _, id := range []string{"t1", "t2", "t3", "t4"} {
				seedTrack(id, model.DefaultLibraryID, "shared-album", false)
			}
			// A fifth track on a different album is a second identity.
			seedAlbumHash("other-album", "cccc444455556666")
			seedTrack("t5", model.DefaultLibraryID, "other-album", false)

			items, err := svc.Resolve(ctx, BatchCoverArtRequest{
				IDs: []string{"t1", "t2", "t3", "t4", "t5"}, Size: 200,
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(callCount()).To(Equal(2), "two distinct covers, not five per-track signs")

			sharedURL := items[0].URL
			for i := 0; i < 4; i++ {
				Expect(items[i].CoverArtID).To(Equal("al-shared-album_aabb111122223333"))
				Expect(items[i].URL).To(Equal(sharedURL))
			}
			Expect(items[4].CoverArtID).To(Equal("al-other-album_cccc444455556666"))
			Expect(items[4].URL).ToNot(Equal(sharedURL))
		})

		It("gives an embedded-art track its own media-file identity, distinct from the album fallback", func() {
			seedAlbumHash("album-e", "eeee111122223333")
			seedTrack("embedded", model.DefaultLibraryID, "album-e", true)
			seedTrack("fallback", model.DefaultLibraryID, "album-e", false)

			items, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"embedded", "fallback"}})
			Expect(err).ToNot(HaveOccurred())
			Expect(items[0].CoverArtID).To(HavePrefix("mf-embedded"))
			Expect(items[1].CoverArtID).To(Equal("al-album-e_eeee111122223333"))
			Expect(items[0].URL).ToNot(Equal(items[1].URL))
		})

		It("deduplicates repeated input IDs without losing positions", func() {
			seedAlbumHash("album-x", "1111222233334444")
			seedTrack("s1", model.DefaultLibraryID, "album-x", false)

			items, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1", "s1", "s1"}})
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(HaveLen(3))
			Expect(callCount()).To(Equal(1))
			Expect(items[0].URL).To(Equal(items[1].URL))
			Expect(items[1].URL).To(Equal(items[2].URL))
		})

		It("passes size and square crop into every signed URL", func() {
			seedTrack("s1", model.DefaultLibraryID, "album-a", false)
			seedTrack("s2", model.DefaultLibraryID, "album-b", false)

			_, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1", "s2"}, Size: 400, Square: true})
			Expect(err).ToNot(HaveOccurred())
			Expect(*calls).To(HaveLen(2))
			for _, call := range *calls {
				Expect(call.size).To(Equal(400))
				Expect(call.square).To(BeTrue())
			}
		})

		It("distinguishes square crop from aspect-preserving resize by identity key inputs", func() {
			seedAlbumHash("album-c", "7777888899990000")
			seedTrack("s1", model.DefaultLibraryID, "album-c", false)

			rect, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1"}, Size: 300, Square: false})
			Expect(err).ToNot(HaveOccurred())
			square, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1"}, Size: 300, Square: true})
			Expect(err).ToNot(HaveOccurred())
			Expect(rect[0].URL).ToNot(Equal(square[0].URL))
		})

		It("returns an empty slice-shaped result for no IDs", func() {
			items, err := svc.Resolve(ctx, BatchCoverArtRequest{})
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(BeEmpty())
			Expect(callCount()).To(BeZero())
		})
	})

	Describe("library visibility", func() {
		var restricted model.User

		BeforeEach(func() {
			lib2 := &model.Library{ID: 2, Name: "Second", Path: "testfile:///music2"}
			Expect(ds.Library().Put(asAdmin(ctx), lib2)).To(Succeed())

			restricted = model.User{ID: "restricted-1", UserName: "restricted", IsAdmin: false, NewPassword: "pw"}
			Expect(ds.User().Put(ctx, &restricted)).To(Succeed())
			Expect(ds.User().SetUserLibraries(ctx, restricted.ID, []int{model.DefaultLibraryID})).To(Succeed())
		})

		It("hides tracks in libraries the caller cannot access, with no extra detail", func() {
			seedTrack("visible", model.DefaultLibraryID, "album-v", false)
			seedTrack("hidden", 2, "album-h", false)

			userCtx := request.WithUser(ctx, restricted)
			items, err := svc.Resolve(userCtx, BatchCoverArtRequest{IDs: []string{"visible", "hidden", "ghost"}})
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(HaveLen(3))
			Expect(items[0].Error).To(BeEmpty())
			Expect(items[1].Error).To(Equal("not_found"), "no-access and unknown IDs return the same opaque error")
			Expect(items[2].Error).To(Equal("not_found"))
			Expect(items[1].URL).To(BeEmpty())
			Expect(items[2].URL).To(BeEmpty())
		})

		It("lets an admin see both libraries", func() {
			seedTrack("visible", model.DefaultLibraryID, "album-v", false)
			seedTrack("hidden", 2, "album-h", false)

			items, err := svc.Resolve(asAdmin(ctx), BatchCoverArtRequest{IDs: []string{"visible", "hidden"}})
			Expect(err).ToNot(HaveOccurred())
			Expect(items).To(HaveLen(2))
			Expect(items[0].Error).To(BeEmpty())
			Expect(items[1].Error).To(BeEmpty())
		})
	})

	Describe("identity invalidation", func() {
		It("changes the cover identity when the base image changes", func() {
			seedTrack("s1", model.DefaultLibraryID, "album-rev", false)
			seedAlbumHash("album-rev", "0000111122223333")

			before, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1"}, Size: 300})
			Expect(err).ToNot(HaveOccurred())

			// A re-resolution finds different bytes: the worker overwrites the state row's hash.
			seedAlbumHash("album-rev", "ffffeeeeddddcccc")
			after, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"s1"}, Size: 300})
			Expect(err).ToNot(HaveOccurred())

			Expect(after[0].CoverArtID).ToNot(Equal(before[0].CoverArtID))
			Expect(after[0].URL).ToNot(Equal(before[0].URL))
		})
	})

	Describe("concurrent batches", func() {
		It("keeps each batch's order and dedup isolated", func() {
			seedAlbumHash("album-shared", "abcd1234abcd1234")
			for _, id := range []string{"c1", "c2", "c3"} {
				seedTrack(id, model.DefaultLibraryID, "album-shared", false)
			}

			const batches = 8
			var wg sync.WaitGroup
			errs := make(chan error, batches)
			wg.Add(batches)
			for range batches {
				go func() {
					defer wg.Done()
					items, err := svc.Resolve(ctx, BatchCoverArtRequest{IDs: []string{"c1", "c2", "c3"}, Size: 150})
					if err != nil {
						errs <- err
						return
					}
					if len(items) != 3 || items[0].ID != "c1" || items[1].ID != "c2" || items[2].ID != "c3" {
						errs <- errBatchAssertion
						return
					}
					if items[0].URL != items[1].URL || items[1].URL != items[2].URL {
						errs <- errBatchAssertion
					}
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				Expect(err).ToNot(HaveOccurred())
			}
		})
	})
})
