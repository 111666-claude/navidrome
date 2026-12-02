package nativeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/consts"
	"github.com/navidrome/navidrome/core/auth"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/criteria"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/server"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Playlist Rule Preview Endpoint", func() {
	var (
		ctx      context.Context
		ds       model.DataStore
		router   http.Handler
		testUser model.User
		token    string
	)

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		conf.Update(func(c *conf.Options) {
			c.EnableSharing = false
			c.SessionTimeout = time.Minute
			c.SmartPlaylistRefreshDelay = -1 * time.Second
			c.SmartPlaylistPreviewMaxConditions = 100
		})

		ds = persistence.New(db.Db())
		auth.Init(ctx, ds)

		testUser = model.User{ID: "pv-http-user", UserName: "pvhttp", Name: "PV HTTP User", IsAdmin: false, NewPassword: "testpass"}
		Expect(ds.User().Put(ctx, &testUser)).To(Succeed())
		Expect(ds.User().SetUserLibraries(ctx, testUser.ID, []int{model.DefaultLibraryID})).To(Succeed())

		for i := range 5 {
			song := model.MediaFile{
				ID:           fmt.Sprintf("pv-http-%d", i+1),
				Title:        fmt.Sprintf("PVHTTPTOKEN Track %d", i+1),
				Artist:       "PV Artist",
				ArtistID:     "1",
				Album:        "PV Album",
				AlbumID:      "101",
				Path:         fmt.Sprintf("pv-http/%d.mp3", i+1),
				LibraryID:    model.DefaultLibraryID,
				Tags:         model.Tags{},
				Participants: model.Participants{},
				Lyrics:       "[]",
			}
			Expect(ds.MediaFile().Put(ctx, &song)).To(Succeed())
		}

		tok, err := auth.CreateToken(&model.User{ID: testUser.ID, UserName: testUser.UserName})
		Expect(err).ToNot(HaveOccurred())
		token = tok
		router = server.JWTVerifier(newTestRouter(ds, nil, nil, nil))
	})

	do := func(method, path string, body any, withAuth bool) *httptest.ResponseRecorder {
		var reader io.Reader
		switch b := body.(type) {
		case nil:
		case string:
			reader = strings.NewReader(b)
		case []byte:
			reader = bytes.NewReader(b)
		default:
			data, err := json.Marshal(b)
			Expect(err).ToNot(HaveOccurred())
			reader = bytes.NewReader(data)
		}
		req := httptest.NewRequestWithContext(ctx, method, path, reader)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withAuth {
			req.Header.Set(consts.UIAuthorizationHeader, "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	decodePreview := func(rec *httptest.ResponseRecorder) model.PlaylistRulePreview {
		GinkgoHelper()
		var preview model.PlaylistRulePreview
		Expect(json.Unmarshal(rec.Body.Bytes(), &preview)).To(Succeed(), rec.Body.String())
		return preview
	}

	validRule := func() map[string]any {
		return map[string]any{
			"all": []any{
				map[string]any{"contains": map[string]any{"title": "PVHTTPTOKEN"}},
			},
			"sort": "title",
		}
	}

	It("returns total, ordered sample and condition stats for a bare criteria", func() {
		rec := do(http.MethodPost, "/playlist/preview?sampleSize=3", validRule(), true)
		Expect(rec.Code).To(Equal(http.StatusOK), rec.Body.String())

		p := decodePreview(rec)
		Expect(p.Total).To(Equal(int64(5)))
		Expect(p.TopLevel).To(Equal("all"))
		Expect(p.Conditions).To(HaveLen(1))
		Expect(p.Conditions[0].Path).To(Equal("all[0]"))
		Expect(p.Conditions[0].Operator).To(Equal("contains"))
		Expect(p.Conditions[0].Field).To(Equal("title"))
		Expect(p.Conditions[0].Matched).To(Equal(int64(5)))
		Expect(p.QueryCount).To(Equal(3))
		Expect(p.Sample).To(HaveLen(3))
		Expect(p.SampleSize).To(Equal(3))
		Expect(p.Sample[0].ID).To(Equal("pv-http-1"))
		Expect(p.Sample[1].ID).To(Equal("pv-http-2"))
		Expect(p.Sample[2].ID).To(Equal("pv-http-3"))
	})

	It("accepts the rules envelope and the preview-rules alias", func() {
		envelope := map[string]any{
			"rules":      map[string]any{"any": []any{map[string]any{"contains": map[string]any{"title": "PVHTTPTOKEN"}}}},
			"sampleSize": 2,
		}
		rec := do(http.MethodPost, "/playlist/preview-rules", envelope, true)
		Expect(rec.Code).To(Equal(http.StatusOK), rec.Body.String())

		p := decodePreview(rec)
		Expect(p.TopLevel).To(Equal("any"))
		Expect(p.Total).To(Equal(int64(5)))
		Expect(p.Sample).To(HaveLen(2))
		Expect(p.Conditions).To(HaveLen(1))
	})

	It("returns a locatable JSON error for an invalid field", func() {
		body := map[string]any{
			"all": []any{map[string]any{"contains": map[string]any{"pv_http_bogus_field": "x"}}},
		}
		rec := do(http.MethodPost, "/playlist/preview", body, true)
		Expect(rec.Code).To(Equal(http.StatusBadRequest))
		Expect(rec.Header().Get("Content-Type")).To(ContainSubstring("application/json"))

		var errBody map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &errBody)).To(Succeed())
		Expect(errBody["path"]).To(Equal("all[0]"))
		Expect(errBody["field"]).To(ContainSubstring("pv_http_bogus_field"))
		Expect(errBody["error"]).To(ContainSubstring("invalid field in criteria"))
	})

	It("returns 400 with the rules path for malformed JSON", func() {
		rec := do(http.MethodPost, "/playlist/preview", `{"all": [`, true)
		Expect(rec.Code).To(Equal(http.StatusBadRequest))
		var errBody map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &errBody)).To(Succeed())
		Expect(errBody["path"]).To(Equal("rules"))
	})

	It("enforces the configurable query cost cap", func() {
		conf.Update(func(c *conf.Options) { c.SmartPlaylistPreviewMaxConditions = 1 })
		body := map[string]any{
			"all": []any{
				map[string]any{"contains": map[string]any{"title": "PVHTTPTOKEN"}},
				map[string]any{"is": map[string]any{"compilation": false}},
			},
		}
		rec := do(http.MethodPost, "/playlist/preview", body, true)
		Expect(rec.Code).To(Equal(http.StatusBadRequest))
		var errBody map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &errBody)).To(Succeed())
		Expect(errBody["conditionCount"]).To(BeNumerically("==", 2))
		Expect(errBody["limit"]).To(BeNumerically("==", 1))
	})

	It("requires authentication", func() {
		rec := do(http.MethodPost, "/playlist/preview", validRule(), false)
		Expect(rec.Code).To(Equal(http.StatusUnauthorized))
	})

	Describe("GET /playlist/{id}/preview", func() {
		It("previews a saved smart playlist and agrees with the rule", func() {
			rules := &criteria.Criteria{Expression: criteria.All{criteria.Contains{"title": "PVHTTPTOKEN"}}}
			pls := &model.Playlist{ID: "pv-http-saved", Name: "HTTP Saved Smart", OwnerID: testUser.ID, Rules: rules}
			Expect(ds.Playlist().Put(ctx, pls)).To(Succeed())

			rec := do(http.MethodGet, "/playlist/pv-http-saved/preview?sampleSize=10", nil, true)
			Expect(rec.Code).To(Equal(http.StatusOK), rec.Body.String())
			p := decodePreview(rec)
			Expect(p.Total).To(Equal(int64(5)))
			Expect(p.Sample).To(HaveLen(5))
		})

		It("returns 404 for an unknown playlist", func() {
			rec := do(http.MethodGet, "/playlist/missing/preview", nil, true)
			Expect(rec.Code).To(Equal(http.StatusNotFound))
		})
	})
})
