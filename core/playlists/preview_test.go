package playlists_test

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/criteria"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Playlist Rule Preview Service", func() {
	var (
		ctx context.Context
		ds  model.DataStore
		ps  playlists.Playlists
	)

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		conf.Update(func(c *conf.Options) { c.SmartPlaylistRefreshDelay = -1 * time.Second })
		ds = persistence.New(db.Db())
		putUsers(ctx, ds, "preview-user")
		ps = playlists.NewPlaylists(ds, nil)
		// Admin context: library visibility is exercised in the persistence and HTTP suites.
		ctx = asAdmin(ctx)
		putTracks(ctx, ds, model.DefaultLibraryID,
			"pv-svc/alpha-1.mp3", "pv-svc/alpha-2.mp3", "pv-svc/beta-1.mp3")
	})

	previewRules := func(rules *criteria.Criteria, sampleSize int) *model.PlaylistRulePreview {
		GinkgoHelper()
		p, err := ps.PreviewRules(ctx, rules, sampleSize)
		Expect(err).ToNot(HaveOccurred())
		return p
	}

	It("previews parsed rules with totals, stats and a sample", func() {
		rules := &criteria.Criteria{
			Sort: "title",
			Expression: criteria.All{
				criteria.Contains{"title": "alpha"},
			},
		}
		p := previewRules(rules, 10)
		Expect(p.Total).To(Equal(int64(2)))
		Expect(p.Conditions).To(HaveLen(1))
		Expect(p.Conditions[0].Matched).To(Equal(int64(2)))
		Expect(p.Sample).To(HaveLen(2))
	})

	It("parses the stored rules JSON document and previews it", func() {
		raw := []byte(`{
			"all": [
				{"contains": {"title": "alpha"}},
				{"startsWith": {"title": "pv-svc"}}
			],
			"sort": "title",
			"limit": 50
		}`)
		p, err := ps.PreviewRulesJSON(ctx, raw, 1)
		Expect(err).ToNot(HaveOccurred())
		Expect(p.Total).To(Equal(int64(2)))
		Expect(p.Conditions).To(HaveLen(2))
		Expect(p.Sample).To(HaveLen(1))
		// The rule's own materialization limit must not shrink the preview sample window.
		Expect(p.SampleSize).To(Equal(1))
	})

	It("returns a locatable error for malformed JSON", func() {
		_, err := ps.PreviewRulesJSON(ctx, []byte(`{"all": [`), 10)
		Expect(err).To(HaveOccurred())
		var loc *model.CriteriaLocationError
		Expect(errors.As(err, &loc)).To(BeTrue())
		Expect(loc.Path).To(Equal("rules"))
	})

	It("returns a locatable error for an unknown operator key", func() {
		raw := []byte(`{"all": [{"bogus": {"title": "x"}}]}`)
		_, err := ps.PreviewRulesJSON(ctx, raw, 10)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("invalid expression key 'bogus'"))
		var loc *model.CriteriaLocationError
		Expect(errors.As(err, &loc)).To(BeTrue())
		Expect(loc.Path).To(Equal("rules"))
	})

	It("returns the field location for an invalid criteria field", func() {
		raw := []byte(`{"any": [{"contains": {"pv_svc_bogus_field": "x"}}]}`)
		_, err := ps.PreviewRulesJSON(ctx, raw, 10)
		Expect(err).To(HaveOccurred())
		var loc *model.CriteriaLocationError
		Expect(errors.As(err, &loc)).To(BeTrue())
		Expect(loc.Path).To(Equal("any[0]"))
		Expect(loc.Field).To(ContainSubstring("pv_svc_bogus_field"))
	})

	It("does not persist anything when previewing a draft rule", func() {
		before, err := ds.Playlist().CountAll(ctx)
		Expect(err).ToNot(HaveOccurred())
		raw := []byte(`{"all": [{"contains": {"title": "alpha"}}]}`)
		_, err = ps.PreviewRulesJSON(ctx, raw, 10)
		Expect(err).ToNot(HaveOccurred())
		after, err := ds.Playlist().CountAll(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(after).To(Equal(before))
	})

	Describe("PreviewPlaylist", func() {
		It("previews the rules of a saved smart playlist and agrees with its formal refresh", func() {
			rules := &criteria.Criteria{Expression: criteria.All{criteria.Contains{"title": "alpha"}}}
			pls := &model.Playlist{ID: "pv-saved-smart", Name: "Saved Smart", OwnerID: adminUser.ID, Rules: rules}
			putPlaylists(ctx, ds, pls)

			p, err := ps.PreviewPlaylist(ctx, pls.ID, 10)
			Expect(err).ToNot(HaveOccurred())
			Expect(p.Total).To(Equal(int64(2)))

			formal, err := ds.Playlist().GetWithTracks(ctx, pls.ID, true, false)
			Expect(err).ToNot(HaveOccurred())
			Expect(formal.SongCount).To(Equal(2))
			Expect(p.Total).To(Equal(int64(len(formal.Tracks))))
		})

		It("rejects a playlist that is not smart", func() {
			putPlaylists(ctx, ds, &model.Playlist{ID: "pv-plain", Name: "Plain", OwnerID: "preview-user"})
			_, err := ps.PreviewPlaylist(ctx, "pv-plain", 10)
			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, model.ErrValidation)).To(BeTrue())
		})

		It("returns ErrNotFound for an unknown playlist", func() {
			_, err := ps.PreviewPlaylist(ctx, "does-not-exist", 10)
			Expect(errors.Is(err, model.ErrNotFound)).To(BeTrue())
		})

		It("hides a private playlist owned by another user", func() {
			putUsers(ctx, ds, "other-preview-user")
			otherCtx := request.WithUser(ctx, model.User{ID: "other-preview-user", UserName: "other-preview-user"})
			rules := &criteria.Criteria{Expression: criteria.All{criteria.Contains{"title": "alpha"}}}
			putPlaylists(ctx, ds, &model.Playlist{ID: "pv-other-private", Name: "Private", OwnerID: "preview-user", Public: false, Rules: rules})

			_, err := ps.PreviewPlaylist(otherCtx, "pv-other-private", 10)
			Expect(errors.Is(err, model.ErrNotFound)).To(BeTrue())
		})
	})

	It("round-trips the preview JSON shape", func() {
		p := previewRules(&criteria.Criteria{
			Expression: criteria.Any{
				criteria.Contains{"title": "alpha"},
				criteria.Contains{"title": "beta"},
			},
		}, 2)
		b, err := json.Marshal(p)
		Expect(err).ToNot(HaveOccurred())
		var decoded map[string]any
		Expect(json.Unmarshal(b, &decoded)).To(Succeed())
		Expect(decoded["total"]).To(BeNumerically("==", 3))
		Expect(decoded["topLevel"]).To(Equal("any"))
		conds := decoded["conditions"].([]any)
		Expect(conds).To(HaveLen(2))
		Expect(conds[0].(map[string]any)["matched"]).To(BeNumerically("==", 2))
		Expect(conds[1].(map[string]any)["matched"]).To(BeNumerically("==", 1))
	})
})
