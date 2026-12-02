package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/criteria"
	"github.com/navidrome/navidrome/model/request"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PlaylistRepository - Smart Playlist Rule Preview", func() {
	var (
		ctx       context.Context
		repo      model.PlaylistRepository
		mfRepo    model.MediaFileRepository
		suffix    string
		oracleSeq int
	)

	BeforeEach(func() {
		ctx = request.WithUser(log.NewContext(GinkgoT().Context()), adminUser)
		repo = NewPlaylistRepository(testDB())
		mfRepo = NewMediaFileRepository(testDB())
		suffix = fmt.Sprintf("pv%d", time.Now().UnixNano())
		oracleSeq = 0
		conf.Update(func(c *conf.Options) { c.SmartPlaylistRefreshDelay = -1 * time.Second })
	})

	// putPreviewTrack stores n controlled tracks with zero-padded unique titles and years cycling
	// through 2000..2000+yearMod-1.
	putPreviewTracks := func(prefix string, n, yearMod int) []string {
		GinkgoHelper()
		ids := make([]string, 0, n)
		for i := range n {
			song := mf(model.MediaFile{
				ID:       fmt.Sprintf("%s-%05d", prefix, i),
				Title:    fmt.Sprintf("%s Title %05d", prefix, i),
				Path:     fmt.Sprintf("%s/%05d.mp3", prefix, i),
				Year:     2000 + (i % yearMod),
				Album:    "Preview Album " + prefix,
				AlbumID:  "pv-album-" + prefix,
				Artist:   "Preview Artist",
				ArtistID: "pv-artist-" + prefix,
			})
			Expect(mfRepo.Put(ctx, &song)).To(Succeed())
			ids = append(ids, song.ID)
		}
		DeferCleanup(func() {
			_, _ = testDB().ExecContext(ctx, "DELETE FROM media_file WHERE id LIKE ?", prefix+"-%")
		})
		return ids
	}

	// formalTracks is the oracle: materialize the same rules through the production smart playlist
	// refresh path and return the tracks it produced.
	formalTracks := func(rules *criteria.Criteria, ownerID string, userCtx context.Context) model.PlaylistTracks {
		GinkgoHelper()
		oracleSeq++
		pr := NewPlaylistRepository(testDB())
		pls := &model.Playlist{Name: fmt.Sprintf("PV Oracle %s %d", suffix, oracleSeq), OwnerID: ownerID, Rules: rules}
		Expect(pr.Put(userCtx, pls)).To(Succeed())
		DeferCleanup(func() {
			_, _ = testDB().ExecContext(userCtx, "DELETE FROM playlist WHERE id = ?", pls.ID)
		})
		got, err := pr.GetWithTracks(userCtx, pls.ID, true, false)
		Expect(err).ToNot(HaveOccurred())
		return got.Tracks
	}

	trackIDs := func(tracks model.PlaylistTracks) []string {
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = t.MediaFileID
		}
		return ids
	}

	preview := func(rules *criteria.Criteria, opts ...model.PlaylistPreviewOptions) *model.PlaylistRulePreview {
		GinkgoHelper()
		var options model.PlaylistPreviewOptions
		if len(opts) > 0 {
			options = opts[0]
		}
		p, err := repo.PreviewRules(ctx, rules, options)
		Expect(err).ToNot(HaveOccurred())
		return p
	}

	Describe("AND rules", func() {
		It("matches the formal result for totals, per-condition stats and ordered sample", func() {
			prefix := suffix + "and"
			putPreviewTracks(prefix, 2000, 20) // years 2000..2019, each residue 100 times

			rules := &criteria.Criteria{
				Sort: "title",
				Expression: criteria.All{
					criteria.Contains{"title": prefix},
					criteria.Gt{"year": 2010},
				},
			}

			p := preview(rules, model.PlaylistPreviewOptions{SampleSize: 100})

			// Combined total is exactly the rows carrying the unique prefix with year > 2010:
			// residues 2011..2019 are 9 of 20, each with 100 tracks.
			Expect(p.Total).To(Equal(int64(900)))
			Expect(p.TopLevel).To(Equal("all"))
			Expect(p.Conditions).To(HaveLen(2))
			Expect(p.QueryCount).To(Equal(4)) // total + 2 condition counts + sample

			// First condition is fully scoped by the unique prefix: 2000 tracks.
			Expect(p.Conditions[0].Path).To(Equal("all[0]"))
			Expect(p.Conditions[0].Kind).To(Equal("rule"))
			Expect(p.Conditions[0].Operator).To(Equal("contains"))
			Expect(p.Conditions[0].Field).To(Equal("title"))
			Expect(p.Conditions[0].Matched).To(Equal(int64(2000)))

			// Second condition count must equal the formal playlist built from that condition alone.
			yearOnly := &criteria.Criteria{Expression: criteria.All{criteria.Gt{"year": 2010}}}
			yearFormal := formalTracks(yearOnly, adminUser.ID, ctx)
			Expect(p.Conditions[1].Path).To(Equal("all[1]"))
			Expect(p.Conditions[1].Operator).To(Equal("gt"))
			Expect(p.Conditions[1].Field).To(Equal("year"))
			Expect(p.Conditions[1].Matched).To(Equal(int64(len(yearFormal))))
			Expect(p.Conditions[1].Matched).To(BeNumerically(">=", int64(900)))

			// The combined preview total agrees with the formal refresh of the combined rule.
			combinedFormal := formalTracks(rules, adminUser.ID, ctx)
			Expect(p.Total).To(Equal(int64(len(combinedFormal))))

			// The sample is a finite, stably ordered prefix of the formal result.
			Expect(p.Sample).To(HaveLen(100))
			Expect(p.SampleSize).To(Equal(100))
			formalIDs := trackIDs(combinedFormal)
			sampleIDs := make([]string, len(p.Sample))
			for i, mf := range p.Sample {
				sampleIDs[i] = mf.ID
				Expect(mf.Title).To(ContainSubstring(prefix))
			}
			Expect(sampleIDs).To(Equal(formalIDs[:100]))

			// A second preview returns the identical stable sample.
			p2 := preview(rules, model.PlaylistPreviewOptions{SampleSize: 100})
			sampleIDs2 := make([]string, len(p2.Sample))
			for i, mf := range p2.Sample {
				sampleIDs2[i] = mf.ID
			}
			Expect(sampleIDs2).To(Equal(sampleIDs))
		})

		It("caps the returned sample at the configured hard maximum", func() {
			prefix := suffix + "sample"
			putPreviewTracks(prefix, 120, 10)
			rules := &criteria.Criteria{Sort: "title", Expression: criteria.All{criteria.Contains{"title": prefix}}}

			p := preview(rules, model.PlaylistPreviewOptions{SampleSize: 1000})
			Expect(p.Total).To(Equal(int64(120)))
			Expect(p.Sample).To(HaveLen(100))
			Expect(p.SampleSize).To(Equal(100))
		})
	})

	Describe("OR rules", func() {
		It("matches the formal union and reports each top-level condition independently", func() {
			prefix := suffix + "or"
			rows := []struct {
				id    string
				title string
				year  int
			}{
				{"or-01", prefix + " Alpha One", 2001},
				{"or-02", prefix + " Alpha Two", 2012},
				{"or-03", prefix + " Beta One", 2003},
				{"or-04", prefix + " Beta Two", 2014},
				{"or-05", prefix + " Alpha Three", 2005},
				{"or-06", prefix + " Beta Three", 2015},
				{"or-07", prefix + " Gamma One", 2007},
				{"or-08", prefix + " Gamma Two", 2018},
				{"or-09", prefix + " Alpha Four", 2009},
				{"or-10", prefix + " Beta Four", 2010},
				{"or-11", prefix + " Gamma Three", 2011},
				{"or-12", prefix + " Alpha Five", 2020},
			}
			for _, row := range rows {
				song := model.MediaFile{
					ID:           suffix + "-" + row.id,
					Title:        row.title,
					Year:         row.year,
					Path:         prefix + "/" + row.id + ".mp3",
					LibraryID:    1,
					Tags:         model.Tags{},
					Participants: model.Participants{},
					Lyrics:       "[]",
				}
				Expect(mfRepo.Put(ctx, &song)).To(Succeed())
			}
			DeferCleanup(func() {
				_, _ = testDB().ExecContext(ctx, "DELETE FROM media_file WHERE id LIKE ?", suffix+"-or-%")
			})

			rules := &criteria.Criteria{
				Sort: "title",
				Expression: criteria.Any{
					criteria.Contains{"title": prefix + " Beta"},
					criteria.Lt{"year": 2005},
				},
			}
			p := preview(rules, model.PlaylistPreviewOptions{SampleSize: 50})
			Expect(p.TopLevel).To(Equal("any"))
			Expect(p.Conditions).To(HaveLen(2))
			Expect(p.Conditions[0].Path).To(Equal("any[0]"))
			Expect(p.Conditions[0].Operator).To(Equal("contains"))
			Expect(p.Conditions[1].Path).To(Equal("any[1]"))
			Expect(p.Conditions[1].Operator).To(Equal("lt"))

			betaOnly := &criteria.Criteria{Expression: criteria.All{criteria.Contains{"title": prefix + " Beta"}}}
			yearOnly := &criteria.Criteria{Expression: criteria.All{criteria.Lt{"year": 2005}}}
			betaFormal := formalTracks(betaOnly, adminUser.ID, ctx)
			yearFormal := formalTracks(yearOnly, adminUser.ID, ctx)
			orFormal := formalTracks(rules, adminUser.ID, ctx)

			// Each top-level statistic is exactly what the formal path returns for that condition.
			Expect(p.Conditions[0].Matched).To(Equal(int64(len(betaFormal))))
			Expect(p.Conditions[1].Matched).To(Equal(int64(len(yearFormal))))
			// The union total agrees with the formal OR refresh and obeys set semantics.
			Expect(p.Total).To(Equal(int64(len(orFormal))))
			Expect(p.Total).To(BeNumerically(">=", p.Conditions[0].Matched))
			Expect(p.Total).To(BeNumerically(">=", p.Conditions[1].Matched))
			Expect(p.Total).To(BeNumerically("<=", p.Conditions[0].Matched+p.Conditions[1].Matched))

			// The overlapping rows are counted once and the controlled union members are all present
			// in the formal result the preview is checked against.
			formalIDs := trackIDs(orFormal)
			for _, id := range []string{suffix + "-or-01", suffix + "-or-03", suffix + "-or-04", suffix + "-or-06", suffix + "-or-10"} {
				Expect(formalIDs).To(ContainElement(id))
			}
			sampleIDs := make([]string, 0, len(p.Sample))
			seen := make(map[string]struct{}, len(p.Sample))
			for _, mf := range p.Sample {
				sampleIDs = append(sampleIDs, mf.ID)
				_, dup := seen[mf.ID]
				Expect(dup).To(BeFalse(), "sample must not contain duplicate tracks")
				seen[mf.ID] = struct{}{}
			}
			Expect(sampleIDs).To(HaveLen(len(p.Sample)))
		})

		It("stats nested groups as top-level conditions with full paths", func() {
			prefix := suffix + "nested"
			putPreviewTracks(prefix, 20, 10)
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Contains{"title": prefix},
					criteria.Any{
						criteria.Gt{"year": 2005},
						criteria.Lt{"year": 2002},
					},
				},
			}
			p := preview(rules, model.PlaylistPreviewOptions{SampleSize: 10})
			Expect(p.Conditions).To(HaveLen(2))
			Expect(p.Conditions[0].Path).To(Equal("all[0]"))
			Expect(p.Conditions[0].Kind).To(Equal("rule"))
			Expect(p.Conditions[1].Path).To(Equal("all[1]"))
			Expect(p.Conditions[1].Kind).To(Equal("group"))
			Expect(p.Conditions[1].Operator).To(Equal("any"))
			// The nested group's count is the formal result of that group as a standalone rule.
			nestedOnly := &criteria.Criteria{Expression: rules.Expression.(criteria.All)[1]}
			nestedFormal := formalTracks(nestedOnly, adminUser.ID, ctx)
			Expect(p.Conditions[1].Matched).To(Equal(int64(len(nestedFormal))))
		})
	})

	Describe("library permission filtering", func() {
		It("only counts and samples tracks from libraries the current user can access", func() {
			adminCtx, lib2, restricted := restrictedFixture(suffix + "-twolib")

			lib1ID := suffix + "-lib1-song"
			lib2ID := suffix + "-lib2-song"
			commonTitle := suffix + " TwoLib Track"
			lib1Song := model.MediaFile{
				ID: lib1ID, Title: commonTitle + " One", Artist: "Preview Artist", ArtistID: "1",
				Album: "TwoLib Album", AlbumID: "101", Path: suffix + "/lib1.mp3", LibraryID: 1,
				Tags: model.Tags{}, Participants: model.Participants{}, Lyrics: "[]",
			}
			lib2Song := model.MediaFile{
				ID: lib2ID, Title: commonTitle + " Two", Artist: "Preview Artist", ArtistID: "1",
				Album: "TwoLib Album", AlbumID: "101", Path: suffix + "/lib2.mp3", LibraryID: lib2.ID,
				Tags: model.Tags{}, Participants: model.Participants{}, Lyrics: "[]",
			}
			Expect(mfRepo.Put(ctx, &lib1Song)).To(Succeed())
			Expect(mfRepo.Put(ctx, &lib2Song)).To(Succeed())
			DeferCleanup(func() {
				_, _ = testDB().ExecContext(ctx, "DELETE FROM media_file WHERE id IN (?, ?)", lib1ID, lib2ID)
			})

			rules := &criteria.Criteria{Sort: "title", Expression: criteria.All{criteria.Contains{"title": commonTitle}}}

			// Admin sees both libraries.
			adminPreview, err := repo.PreviewRules(adminCtx, rules, model.PlaylistPreviewOptions{SampleSize: 50})
			Expect(err).ToNot(HaveOccurred())
			Expect(adminPreview.Total).To(Equal(int64(2)))
			adminIDs := []string{adminPreview.Sample[0].ID, adminPreview.Sample[1].ID}
			Expect(adminIDs).To(ConsistOf(lib1ID, lib2ID))

			// Restricted user granted only library 1 sees exactly the lib1 track.
			rctx := request.WithUser(GinkgoT().Context(), model.User{ID: restricted.ID, UserName: restricted.UserName, IsAdmin: false})
			restrictedRepo := NewPlaylistRepository(testDB())
			rp, err := restrictedRepo.PreviewRules(rctx, rules, model.PlaylistPreviewOptions{SampleSize: 50})
			Expect(err).ToNot(HaveOccurred())
			Expect(rp.Total).To(Equal(int64(1)))
			Expect(rp.Conditions[0].Matched).To(Equal(int64(1)))
			Expect(rp.Sample).To(HaveLen(1))
			Expect(rp.Sample[0].ID).To(Equal(lib1ID))

			// The formal refresh as the restricted user produces the same visible result.
			formal := formalTracks(rules, restricted.ID, rctx)
			Expect(trackIDs(formal)).To(Equal([]string{lib1ID}))
		})
	})

	Describe("invalid rules", func() {
		It("returns a locatable error naming the invalid field and path", func() {
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Contains{"pv_no_such_field_" + suffix: "x"},
				},
			}
			_, err := repo.PreviewRules(ctx, rules, model.PlaylistPreviewOptions{})
			Expect(err).To(HaveOccurred())
			var loc *model.CriteriaLocationError
			Expect(errors.As(err, &loc)).To(BeTrue())
			Expect(loc.Path).To(Equal("all[0]"))
			Expect(loc.Field).To(ContainSubstring("pv_no_such_field_"))
			Expect(err.Error()).To(ContainSubstring("all[0]"))
			Expect(err.Error()).To(ContainSubstring("invalid field in criteria"))
		})

		It("locates an invalid field nested inside a group", func() {
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Any{
						criteria.Gt{"pv_bogus_nested_" + suffix: 1},
					},
				},
			}
			_, err := repo.PreviewRules(ctx, rules, model.PlaylistPreviewOptions{})
			Expect(err).To(HaveOccurred())
			var loc *model.CriteriaLocationError
			Expect(errors.As(err, &loc)).To(BeTrue())
			Expect(loc.Path).To(Equal("all[0].any[0]"))
			Expect(loc.Field).To(ContainSubstring("pv_bogus_nested_"))
		})

		It("rejects a nil rule expression without touching the database", func() {
			before, err := countPlaylists(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = repo.PreviewRules(ctx, &criteria.Criteria{}, model.PlaylistPreviewOptions{})
			Expect(err).To(HaveOccurred())
			var loc *model.CriteriaLocationError
			Expect(errors.As(err, &loc)).To(BeTrue())
			after, err := countPlaylists(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(after).To(Equal(before))
		})
	})

	Describe("query cost cap", func() {
		It("rejects rules with more top-level conditions than the configured cap", func() {
			conf.Update(func(c *conf.Options) { c.SmartPlaylistPreviewMaxConditions = 2 })
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Contains{"title": suffix + "cap"},
					criteria.Gt{"year": 2000},
					criteria.Is{"compilation": false},
				},
			}
			_, err := repo.PreviewRules(ctx, rules, model.PlaylistPreviewOptions{})
			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, model.ErrPlaylistPreviewTooComplex)).To(BeTrue())
			var cost *model.PlaylistPreviewCostError
			Expect(errors.As(err, &cost)).To(BeTrue())
			Expect(cost.Limit).To(Equal(2))
			Expect(cost.ConditionCount).To(Equal(3))
		})

		It("lets an explicit per-request options cap override the configuration", func() {
			conf.Update(func(c *conf.Options) { c.SmartPlaylistPreviewMaxConditions = 1 })
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Contains{"title": suffix + "cap2"},
					criteria.Gt{"year": 2000},
				},
			}
			_, err := repo.PreviewRules(ctx, rules, model.PlaylistPreviewOptions{MaxConditions: 2})
			Expect(err).ToNot(HaveOccurred())
		})

		It("evaluates rules exactly at the cap", func() {
			conf.Update(func(c *conf.Options) { c.SmartPlaylistPreviewMaxConditions = 2 })
			prefix := suffix + "capok"
			putPreviewTracks(prefix, 5, 5)
			rules := &criteria.Criteria{
				Expression: criteria.All{
					criteria.Contains{"title": prefix},
					criteria.Gt{"year": 1999},
				},
			}
			p := preview(rules)
			Expect(p.Conditions).To(HaveLen(2))
			Expect(p.Total).To(Equal(int64(5)))
		})
	})

	Describe("read-only guarantees", func() {
		It("does not refresh or persist referenced child playlists", func() {
			childToken := suffix + "child-token"
			childSong := model.MediaFile{
				ID: suffix + "-child-song", Title: childToken + " Track", Path: suffix + "/child.mp3",
				LibraryID: 1, Tags: model.Tags{}, Participants: model.Participants{}, Lyrics: "[]",
			}
			Expect(mfRepo.Put(ctx, &childSong)).To(Succeed())
			DeferCleanup(func() {
				_, _ = testDB().ExecContext(ctx, "DELETE FROM media_file WHERE id = ?", childSong.ID)
			})

			child := &model.Playlist{
				Name: "PV Child " + suffix, OwnerID: adminUser.ID, Public: true,
				Rules: &criteria.Criteria{Expression: criteria.All{criteria.Contains{"title": childToken}}},
			}
			pr := NewPlaylistRepository(testDB())
			Expect(pr.Put(ctx, child)).To(Succeed())
			DeferCleanup(func() {
				_, _ = testDB().ExecContext(ctx, "DELETE FROM playlist WHERE id = ?", child.ID)
			})

			// The child has never been evaluated: no materialized tracks and no evaluated_at stamp.
			storedChild, err := pr.Get(ctx, child.ID)
			Expect(err).ToNot(HaveOccurred())
			Expect(storedChild.EvaluatedAt).To(BeNil())
			var childTracks int
			Expect(testDB().QueryRowContext(ctx, "SELECT count(*) FROM playlist_tracks WHERE playlist_id = ?", child.ID).Scan(&childTracks)).To(Succeed())
			Expect(childTracks).To(Equal(0))

			parentRules := &criteria.Criteria{Expression: criteria.All{criteria.InPlaylist{"id": child.ID}}}
			p, err := repo.PreviewRules(ctx, parentRules, model.PlaylistPreviewOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(p.Total).To(Equal(int64(0)), "preview must read the child as-is and must not refresh it")
			Expect(p.Conditions[0].Matched).To(Equal(int64(0)))

			storedChild, err = pr.Get(ctx, child.ID)
			Expect(err).ToNot(HaveOccurred())
			Expect(storedChild.EvaluatedAt).To(BeNil(), "preview must not stamp the child playlist")
			Expect(testDB().QueryRowContext(ctx, "SELECT count(*) FROM playlist_tracks WHERE playlist_id = ?", child.ID).Scan(&childTracks)).To(Succeed())
			Expect(childTracks).To(Equal(0), "preview must not materialize child tracks")

			// Once the child is formally evaluated, the same preview sees its tracks, proving the
			// preview uses the identical inPlaylist visibility/subquery path.
			childWithTracks, err := pr.GetWithTracks(ctx, child.ID, true, false)
			Expect(err).ToNot(HaveOccurred())
			Expect(childWithTracks.Tracks).To(HaveLen(1))
			p2, err := repo.PreviewRules(ctx, parentRules, model.PlaylistPreviewOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(p2.Total).To(Equal(int64(1)))
		})
	})
})

func countPlaylists(ctx context.Context) (int64, error) {
	var n int64
	err := testDB().QueryRowContext(ctx, "SELECT count(*) FROM playlist").Scan(&n)
	return n, err
}
