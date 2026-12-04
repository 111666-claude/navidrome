package scanner

import (
	"context"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/core/metrics"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/server/events"
)

// newPreviewTestDS opens the suite DB on a single fake:// library and returns its DataStore.
func newPreviewTestDS(ctx context.Context, musicURL string) model.DataStore {
	ds := persistence.New(db.Db())
	persistencetest.SetLibraries(ctx, ds, musicURL)
	return ds
}

// runPreviewBaselineScan runs a real full scan through the scanner controller, giving the preview
// a populated library to compare against.
func runPreviewBaselineScan(ctx context.Context, ds model.DataStore) error {
	conf.Update(func(c *conf.Options) { c.DevExternalScanner = false })
	adminCtx := request.WithUser(ctx, model.User{ID: "preview-admin", IsAdmin: true})
	adminUser := model.User{ID: "preview-admin", UserName: "preview-admin", IsAdmin: true, NewPassword: "password"}
	if err := ds.User().Put(adminCtx, &adminUser); err != nil {
		return err
	}
	s := New(adminCtx, ds, events.NoopBroker(),
		playlists.NewPlaylists(ds, artwork.NewUploader(ds)), metrics.NewNoopInstance())
	_, err := s.ScanAll(adminCtx, true)
	return err
}
