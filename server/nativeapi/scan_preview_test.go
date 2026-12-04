package nativeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing/fstest"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/core/auth"
	"github.com/navidrome/navidrome/core/metrics"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/core/storage/storagetest"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/scanner"
	"github.com/navidrome/navidrome/server"
	"github.com/navidrome/navidrome/server/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Scan Preview API", func() {
	var ctx context.Context
	var ds model.DataStore
	var router http.Handler
	var fsys storagetest.FakeFS
	var adminToken, userToken string

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		conf.Update(func(c *conf.Options) {
			c.DevExternalScanner = false
			c.EnableSharing = false
		})
		ds = persistence.New(db.Db())
		auth.Init(ctx, ds)
		router = server.JWTVerifier(newTestRouter(ds, nil, nil, nil))

		adminUser := model.User{ID: "admin-1", UserName: "admin", IsAdmin: true, NewPassword: "adminpass"}
		regularUser := model.User{ID: "user-1", UserName: "regular", IsAdmin: false, NewPassword: "userpass"}
		putUsers(ctx, ds, &adminUser, &regularUser)
		persistencetest.SetLibraries(ctx, ds, "fake:///music")
		lib := model.Library{ID: model.DefaultLibraryID, Name: "Fake Library", Path: "fake:///music"}
		Expect(ds.Library().Put(ctx, &lib)).To(Succeed())

		fsys = storagetest.FakeFS{}
		fsys.SetFiles(fstest.MapFS{
			"Artist/Album/01 - Song One.mp3": storagetest.MP3(storagetest.Track(1, "Song One",
				map[string]any{"album": "Album", "albumartist": "Artist"})),
			"Artist/Album/02 - Song Two.mp3": storagetest.MP3(storagetest.Track(2, "Song Two",
				map[string]any{"album": "Album", "albumartist": "Artist"})),
		})
		storagetest.Register("fake", &fsys)

		adminCtx := request.WithUser(ctx, adminUser)
		s := scanner.New(adminCtx, ds, events.NoopBroker(),
			playlists.NewPlaylists(ds, artwork.NewUploader(ds)), metrics.NewNoopInstance())
		_, err := s.ScanAll(adminCtx, true)
		Expect(err).ToNot(HaveOccurred())

		var err2 error
		adminToken, err2 = auth.CreateToken(&adminUser)
		Expect(err2).ToNot(HaveOccurred())
		userToken, err2 = auth.CreateToken(&regularUser)
		Expect(err2).ToNot(HaveOccurred())
	})

	Describe("GET /scan/preview", func() {
		It("returns a stable read-only report for an admin", func() {
			req := createAuthenticatedRequest("GET", "/scan/preview?libraryId=1&sampleLimit=5", nil, adminToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			Expect(w.Code).To(Equal(http.StatusOK))
			var report scanner.PreviewReport
			Expect(json.Unmarshal(w.Body.Bytes(), &report)).To(Succeed())
			Expect(report.ReadOnly).To(BeTrue())
			Expect(report.SchemaVersion).To(Equal(1))
			Expect(report.LibraryID).To(Equal(1))
			Expect(report.Counts).To(Equal(scanner.PreviewCounts{}))
			Expect(report.Totals.AudioFilesSeen).To(Equal(2))
		})

		It("reports a newly added file", func() {
			fsys.Add("Artist/Album/03 - New Song.mp3", storagetest.MP3(storagetest.Track(3, "New Song",
				map[string]any{"album": "Album", "albumartist": "Artist"})))

			req := createAuthenticatedRequest("GET", "/scan/preview?libraryId=1", nil, adminToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			Expect(w.Code).To(Equal(http.StatusOK))
			var report scanner.PreviewReport
			Expect(json.Unmarshal(w.Body.Bytes(), &report)).To(Succeed())
			Expect(report.Counts.Added).To(Equal(1))
		})

		It("rejects a missing or non-numeric libraryId", func() {
			req := createAuthenticatedRequest("GET", "/scan/preview", nil, adminToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusBadRequest))

			req = createAuthenticatedRequest("GET", "/scan/preview?libraryId=abc", nil, adminToken)
			w = httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusBadRequest))
		})

		It("rejects a negative sampleLimit", func() {
			req := createAuthenticatedRequest("GET", "/scan/preview?libraryId=1&sampleLimit=-3", nil, adminToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusBadRequest))
		})

		It("denies access to regular users", func() {
			req := createAuthenticatedRequest("GET", "/scan/preview?libraryId=1", nil, userToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusForbidden))
		})

		It("denies access without authentication", func() {
			req := createUnauthenticatedRequest("GET", "/scan/preview?libraryId=1", nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusUnauthorized))
		})

		It("returns 404 when the library does not exist", func() {
			req := createAuthenticatedRequest("GET", "/scan/preview?libraryId=999", nil, adminToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusInternalServerError))
		})
	})
})
