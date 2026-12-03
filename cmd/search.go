package cmd

import (
	"context"
	"fmt"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/persistence"
	"github.com/spf13/cobra"
)

var searchRebuildForce bool

func init() {
	rootCmd.AddCommand(searchRoot)

	searchRebuildCmd.Flags().BoolVarP(&searchRebuildForce, "force", "f", false, "bypass rebuild confirmation")
	searchRoot.AddCommand(searchRebuildCmd)
}

var (
	searchRoot = &cobra.Command{
		Use:   "search",
		Short: "Search index maintenance",
	}

	searchRebuildCmd = &cobra.Command{
		Use:   "rebuild",
		Short: "Rebuild the full-text search index",
		Long: "Drop and rebuild the full-text search index from the library data. Fixes a corrupted " +
			"or desynced search index without any data loss. Note that 'navidrome doctor' detects a " +
			"corrupted index, but cannot tell when the index has merely drifted out of sync with the " +
			"library. This must be done offline",
		Run: func(cmd *cobra.Command, _ []string) {
			runSearchRebuild(cmd.Context())
		},
	}
)

func runSearchRebuild(ctx context.Context) {
	requireExistingDB()

	if !searchRebuildForce && !confirmYES("This will rebuild the search index. Make sure Navidrome is not running.") {
		log.Warn("Rebuild cancelled")
		return
	}

	fmt.Println("Rebuilding the search index...")
	err := db.RebuildFTS(ctx, db.Db())
	if err != nil {
		db.Close(ctx)
		log.Fatal("Error rebuilding the search index", err)
	}

	if conf.Server().Search.Lyrics {
		fmt.Println("Rebuilding the lyrics search index...")
		ds := CreateDataStore()
		maintainer, ok := ds.(model.LyricsSearchIndexMaintainer)
		if !ok {
			db.Close(ctx)
			log.Fatal("DataStore does not support the lyrics search index")
		}
		if err := maintainer.RebuildLyricsIndex(ctx); err != nil {
			db.Close(ctx)
			log.Fatal("Error rebuilding the lyrics search index", err)
		}
		if err := ds.Property().Put(ctx, persistence.LyricsFTSActiveKey, "1"); err != nil {
			db.Close(ctx)
			log.Fatal("Error recording lyrics index state", err)
		}
	}
	db.Close(ctx)
	fmt.Println("Search index rebuilt successfully.")
}
