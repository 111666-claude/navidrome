package scanner_test

import (
	"context"
	"database/sql"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/core/metrics"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence/persistencetest"
	"github.com/navidrome/navidrome/scanner"
	"github.com/navidrome/navidrome/server/events"
)

func dbForPreview() *sql.DB {
	return db.Db()
}

func persistencetestSetLibrariesExternal(ctx context.Context, ds model.DataStore, paths ...string) []int {
	return persistencetest.SetLibraries(ctx, ds, paths...)
}

// runBaselineScanExternal runs a real full scan so the preview has populated state to diff against.
func runBaselineScanExternal(ctx context.Context, ds model.DataStore) error {
	conf.Update(func(c *conf.Options) { c.DevExternalScanner = false })
	adminCtx := request.WithUser(ctx, model.User{ID: "123", IsAdmin: true})
	adminUser := model.User{ID: "123", UserName: "admin", IsAdmin: true, NewPassword: "password"}
	if err := ds.User().Put(adminCtx, &adminUser); err != nil {
		return err
	}
	s := scanner.New(adminCtx, ds, events.NoopBroker(),
		playlists.NewPlaylists(ds, artwork.NewUploader(ds)), metrics.NewNoopInstance())
	_, err := s.ScanAll(adminCtx, true)
	return err
}
