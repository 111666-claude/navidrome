package scanner

import (
	"context"
	"testing/fstest"
	"time"

	"github.com/navidrome/navidrome/core/storage/storagetest"
	"github.com/navidrome/navidrome/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// churningFS wraps a FakeFS and touches one file exactly once, when the preview's walk has
// finished but before its drift re-check runs. It keeps the staleness spec deterministic instead
// of relying on a racing goroutine.
type churningFS struct {
	*storagetest.FakeFS
	churnPath string
	churned   bool
}

func (c *churningFS) churn() {
	if c.churned {
		return
	}
	c.churned = true
	c.Touch(c.churnPath, time.Now().Add(time.Minute))
}

var _ = Describe("PreviewLibrary drift detection", func() {
	var ctx context.Context
	var fsys *churningFS

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		fake := storagetest.FakeFS{}
		fake.SetFiles(fstest.MapFS{
			"Artist/Album/01 - Song One.mp3": storagetest.MP3(storagetest.Track(1, "Song One",
				map[string]any{"album": "Album", "albumartist": "Artist"})),
			"Artist/Album/02 - Song Two.mp3": storagetest.MP3(storagetest.Track(2, "Song Two",
				map[string]any{"album": "Album", "albumartist": "Artist"})),
		})
		fsys = &churningFS{FakeFS: &fake, churnPath: "Artist/Album/01 - Song One.mp3"}
		storagetest.Register("fake-preview-stale", fsys.FakeFS)
	})

	It("flags the report stale when a walked folder changes after the walk", func() {
		ds := newPreviewTestDS(ctx, "fake-preview-stale:///music")
		lib := model.Library{ID: model.DefaultLibraryID, Name: "Stale Library", Path: "fake-preview-stale:///music"}
		Expect(ds.Library().Put(ctx, &lib)).To(Succeed())
		Expect(runPreviewBaselineScan(ctx, ds)).To(Succeed())

		report, err := PreviewLibrary(ctx, ds, lib.ID, PreviewOptions{
			Mode:               PreviewModeFull,
			SampleLimit:        5,
			afterFoldersWalked: fsys.churn,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(report.Stale).To(BeTrue())
		Expect(report.StaleChanges).ToNot(BeEmpty())
		Expect(fsys.churned).To(BeTrue())
	})
})
