package scanner_test

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"testing/fstest"

	"github.com/navidrome/navidrome/consts"
	"github.com/navidrome/navidrome/core/storage/storagetest"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/scanner"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// readOnlyDS fails every write-oriented DataStore and repository call a preview could reach.
// A green preview against this guard is evidence the feature never mutates persisted state.
type readOnlyDS struct {
	model.DataStore
}

var errWriteBlocked = errors.New("write blocked: scan preview must be read-only")

func (r readOnlyDS) WithTx(func(model.DataStore) error, ...string) error {
	return errWriteBlocked
}

func (r readOnlyDS) WithTxImmediate(func(model.DataStore) error, ...string) error {
	return errWriteBlocked
}

func (r readOnlyDS) WithTxRetry(_ context.Context, _ func(context.Context, model.DataStore) error, _ ...string) error {
	return errWriteBlocked
}

func (r readOnlyDS) GC(context.Context, ...int) error { return errWriteBlocked }

func (r readOnlyDS) MediaFile() model.MediaFileRepository {
	return readOnlyMediaFile{MediaFileRepository: r.DataStore.MediaFile()}
}

func (r readOnlyDS) Folder() model.FolderRepository {
	return readOnlyFolder{FolderRepository: r.DataStore.Folder()}
}

type readOnlyMediaFile struct {
	model.MediaFileRepository
}

func (readOnlyMediaFile) Put(context.Context, *model.MediaFile) error { return errWriteBlocked }
func (readOnlyMediaFile) Delete(context.Context, string) error        { return errWriteBlocked }
func (readOnlyMediaFile) MarkMissing(context.Context, bool, ...*model.MediaFile) error {
	return errWriteBlocked
}
func (readOnlyMediaFile) MarkMissingByFolder(context.Context, bool, ...string) error {
	return errWriteBlocked
}
func (readOnlyMediaFile) DeleteMissing(context.Context, []string) error   { return errWriteBlocked }
func (readOnlyMediaFile) DeleteAllMissing(context.Context) (int64, error) { return 0, errWriteBlocked }

type readOnlyFolder struct {
	model.FolderRepository
}

func (readOnlyFolder) Put(context.Context, *model.Folder) error           { return errWriteBlocked }
func (readOnlyFolder) MarkMissing(context.Context, bool, ...string) error { return errWriteBlocked }

var _ = Describe("PreviewLibrary", func() {
	var ctx context.Context
	var ds model.DataStore
	var fsys storagetest.FakeFS
	var lib model.Library

	beatles := func(title string, track int) *fstest.MapFile {
		return storagetest.MP3(storagetest.Track(track, title,
			_t{"album": "Revolver", "albumartist": "The Beatles"}))
	}

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		ds = persistence.New(dbForPreview())
		persistencetestSetLibrariesExternal(ctx, ds, "fake:///music")
		lib = model.Library{ID: model.DefaultLibraryID, Name: "Fake Library", Path: "fake:///music"}
		Expect(ds.Library().Put(ctx, &lib)).To(Succeed())

		fsys = createFS(fstest.MapFS{
			"The Beatles/Revolver/01 - Taxman.mp3":        beatles("Taxman", 1),
			"The Beatles/Revolver/02 - Eleanor Rigby.mp3": beatles("Eleanor Rigby", 2),
			"The Beatles/Help!/01 - Help!.mp3": storagetest.MP3(storagetest.Track(1, "Help!",
				_t{"album": "Help!", "albumartist": "The Beatles"})),
			"Skip/01 - Skip Song.mp3": storagetest.MP3(storagetest.Track(1, "Skip Song",
				_t{"album": "Skip Album", "albumartist": "The Beatles"})),
		})
		Expect(runBaselineScanExternal(ctx, ds)).To(Succeed())
	})

	It("reports zero changes for a stable tree", func() {
		report, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{SampleLimit: 5})
		Expect(err).ToNot(HaveOccurred())
		Expect(report.SchemaVersion).To(Equal(1))
		Expect(report.ReadOnly).To(BeTrue())
		Expect(report.Stale).To(BeFalse())
		Expect(report.Counts).To(Equal(scanner.PreviewCounts{}))
		Expect(report.Totals.AudioFilesSeen).To(Equal(4))
		Expect(report.Samples.Added).To(BeEmpty())
		Expect(report.Samples.Updated).To(BeEmpty())
		Expect(report.Samples.Moved).To(BeEmpty())
		Expect(report.Samples.Missing).To(BeEmpty())
	})

	It("classifies adds, updates, moves and missing files with capped samples", func() {
		fsys.Add("The Beatles/Revolver/03 - New Song.mp3", beatles("New Song", 3))
		fsys.UpdateTags("The Beatles/Revolver/01 - Taxman.mp3", _t{"title": "Taxman Remixed"})
		fsys.Move("The Beatles/Help!/01 - Help!.mp3", "The Beatles/Revolver/04 - Help Moved.mp3")
		fsys.Remove("The Beatles/Revolver/02 - Eleanor Rigby.mp3")
		addIgnoreRule(&fsys, "Skip/")

		report, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{SampleLimit: 20})
		Expect(err).ToNot(HaveOccurred())
		Expect(report.Stale).To(BeFalse())
		Expect(report.Counts).To(Equal(scanner.PreviewCounts{Added: 1, Updated: 1, Moved: 1, Missing: 2}))

		Expect(report.Samples.Added).To(HaveLen(1))
		Expect(report.Samples.Added[0].Path).To(HaveSuffix("03 - New Song.mp3"))
		Expect(report.Samples.Updated).To(HaveLen(1))
		Expect(report.Samples.Updated[0].Path).To(HaveSuffix("01 - Taxman.mp3"))
		Expect(report.Samples.Updated[0].Title).To(Equal("Taxman Remixed"))
		Expect(report.Samples.Moved).To(HaveLen(1))
		Expect(report.Samples.Moved[0].OldPath).To(HaveSuffix("Help!/01 - Help!.mp3"))
		Expect(report.Samples.Moved[0].Path).To(HaveSuffix("04 - Help Moved.mp3"))
		Expect(report.Samples.Moved[0].Match).To(BeElementOf(
			scanner.MoveMatchExact, scanner.MoveMatchSamePID, scanner.MoveMatchEquivalent))
		missingPaths := pathsOf(report.Samples.Missing)
		Expect(missingPaths).To(ContainElements(
			HaveSuffix("02 - Eleanor Rigby.mp3"),
			HaveSuffix("Skip/01 - Skip Song.mp3"),
		))

		capped, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{SampleLimit: 1})
		Expect(err).ToNot(HaveOccurred())
		Expect(capped.Counts).To(Equal(report.Counts), "counts must stay exact when samples are capped")
		Expect(capped.Samples.Added).To(HaveLen(1))
		Expect(capped.Samples.Missing).To(HaveLen(1))
	})

	It("honors .ndignore directory exclusions", func() {
		fsys.MapFS["Blocked"] = &fstest.MapFile{Mode: fs.ModeDir}
		fsys.Add("Blocked/01 - Blocked Song.mp3", storagetest.MP3(storagetest.Track(1, "Blocked Song",
			_t{"album": "Blocked Album", "albumartist": "The Beatles"})))
		addIgnoreRule(&fsys, "Blocked/")

		report, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{})
		Expect(err).ToNot(HaveOccurred())
		// Nothing was added: the new tree's only new file is ignored, and the DB has no Blocked row.
		Expect(report.Counts.Added).To(BeZero())
		allSeen := report.Totals.AudioFilesSeen
		Expect(allSeen).To(Equal(4), "the ignored directory must not be walked as audio")
	})

	It("never writes through the DataStore", func() {
		fsys.Add("The Beatles/Revolver/03 - New Song.mp3", beatles("New Song", 3))
		fsys.Remove("The Beatles/Revolver/02 - Eleanor Rigby.mp3")

		guard := readOnlyDS{DataStore: ds}
		report, err := scanner.PreviewLibrary(ctx, guard, lib.ID, scanner.PreviewOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(report.Counts.Added).To(Equal(1))
		Expect(report.Counts.Missing).To(Equal(1))
	})

	It("reconciles a pre-existing missing row when the same-PID file reappears elsewhere", func() {
		// First make Help! a missing row exactly like an earlier interrupted scan would leave it.
		helpPath := "The Beatles/Help!/01 - Help!.mp3"
		helpRow, err := ds.MediaFile().FindByPaths(ctx, []string{helpPath})
		Expect(err).ToNot(HaveOccurred())
		Expect(helpRow).To(HaveLen(1))
		Expect(ds.MediaFile().MarkMissing(ctx, true, &helpRow[0])).To(Succeed())
		fsys.Remove(helpPath)

		// The file returns in a new folder with the same tags, so the PID group pairs them as a move.
		fsys.Add("The Beatles/Revolver/04 - Help Moved.mp3", storagetest.MP3(storagetest.Track(1, "Help!",
			_t{"album": "Help!", "albumartist": "The Beatles"})))

		report, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(report.Counts.Moved).To(Equal(1))
		Expect(report.Counts.Added).To(BeZero(), "the returning file is a move, not an add")
		Expect(report.Counts.Missing).To(BeZero(), "the previously missing row is reconciled by the move")
		Expect(report.Samples.Moved[0].OldPath).To(HaveSuffix(helpPath))
	})

	It("rejects an invalid mode and a negative sample limit", func() {
		_, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{Mode: "sideways"})
		Expect(err).To(MatchError(ContainSubstring("invalid preview mode")))
		_, err = scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{SampleLimit: -1})
		Expect(err).To(MatchError(ContainSubstring("sample limit")))
	})

	It("only processes outdated folders in quick mode", func() {
		// A tag edit with the original modtime preserved leaves the folder hash unchanged,
		// exactly the change a quick scan cannot see.
		origModTime := fsys.MapFS["The Beatles/Revolver/01 - Taxman.mp3"].ModTime
		fsys.UpdateTags("The Beatles/Revolver/01 - Taxman.mp3",
			_t{"comment": "invisible to a quick scan"}, origModTime)

		quick, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{Mode: scanner.PreviewModeQuick})
		Expect(err).ToNot(HaveOccurred())
		Expect(quick.Mode).To(Equal(scanner.PreviewModeQuick))
		Expect(quick.Counts.Updated).To(BeZero())

		full, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{Mode: scanner.PreviewModeFull})
		Expect(err).ToNot(HaveOccurred())
		Expect(full.Counts.Updated).To(Equal(1))
	})

	It("resolves libraries by ID and by name", func() {
		byID, err := scanner.ResolveLibrary(ctx, ds, strconv.Itoa(lib.ID))
		Expect(err).ToNot(HaveOccurred())
		Expect(byID.ID).To(Equal(lib.ID))

		byName, err := scanner.ResolveLibrary(ctx, ds, lib.Name)
		Expect(err).ToNot(HaveOccurred())
		Expect(byName.ID).To(Equal(lib.ID))

		_, err = scanner.ResolveLibrary(ctx, ds, "no-such-library")
		Expect(err).To(MatchError(ContainSubstring("no library matches")))
	})
})

func pathsOf(samples []scanner.PreviewSample) []string {
	paths := make([]string, len(samples))
	for i, sample := range samples {
		paths[i] = sample.Path
	}
	return paths
}

// addIgnoreRule writes a pattern into the library-root .ndignore, simulating a directory that
// became excluded after the baseline scan.
func addIgnoreRule(fsys *storagetest.FakeFS, pattern string) {
	fsys.Add(consts.ScanIgnoreFile, &fstest.MapFile{Data: []byte(pattern + "\n")})
}
