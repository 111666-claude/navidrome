package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/utils/pl"
)

// PreviewMode selects whether a preview re-reads every file or only the folders a quick scan would.
type PreviewMode string

const (
	PreviewModeFull  PreviewMode = "full"
	PreviewModeQuick PreviewMode = "quick"

	defaultPreviewSampleLimit = 10
	maxPreviewStaleChanges    = 100
	previewSchemaVersion      = 1

	// PreviewNotice explains that a preview never writes and a real scan is required to apply changes.
	PreviewNotice = "Read-only preview: nothing was written. Run a real scan to apply these changes."
)

// PreviewOptions configures a read-only scan preview.
type PreviewOptions struct {
	// ModeFull re-reads every file like a full scan; ModeQuick only considers outdated folders.
	Mode PreviewMode
	// SampleLimit caps the samples in every category. Zero falls back to the default.
	SampleLimit int

	// afterFoldersWalked runs once the whole tree has been walked and classified, before the drift
	// re-check. Tests use it to mutate the tree and exercise staleness deterministically.
	afterFoldersWalked func()
}

// PreviewReport is the JSON contract of a scan preview. It describes what a real scan of the same
// library would do at the time of the preview; it is never a write plan the scanner consumes.
type PreviewReport struct {
	SchemaVersion int            `json:"schemaVersion"`
	ReadOnly      bool           `json:"readOnly"`
	LibraryID     int            `json:"libraryId"`
	LibraryName   string         `json:"libraryName"`
	Mode          PreviewMode    `json:"mode"`
	Counts        PreviewCounts  `json:"counts"`
	Samples       PreviewSamples `json:"samples"`
	Totals        PreviewTotals  `json:"totals"`
	Stale         bool           `json:"stale"`
	StaleChanges  []PreviewDrift `json:"staleChanges"`
	Notice        string         `json:"notice"`
}

// PreviewCounts holds the exact number of changes a real scan would make in each category.
type PreviewCounts struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Moved   int `json:"moved"`
	Missing int `json:"missing"`
}

// PreviewSamples holds up to SampleLimit representative items per category.
type PreviewSamples struct {
	Added   []PreviewSample `json:"added"`
	Updated []PreviewSample `json:"updated"`
	Moved   []PreviewMove   `json:"moved"`
	Missing []PreviewSample `json:"missing"`
}

type PreviewSample struct {
	Path   string `json:"path"`
	Title  string `json:"title,omitempty"`
	Album  string `json:"album,omitempty"`
	Artist string `json:"artist,omitempty"`
}

type PreviewMove struct {
	PreviewSample
	OldPath string `json:"oldPath"`
	Match   string `json:"match"`
}

type PreviewTotals struct {
	AudioFilesSeen int `json:"audioFilesSeen"`
	FoldersSeen    int `json:"foldersSeen"`
}

// PreviewDrift describes one folder whose contents changed while the preview was running.
type PreviewDrift struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

const (
	driftModified = "modified"
	driftRemoved  = "removed"
)

// PreviewLibrary runs a read-only preview of a scan against one library. It reuses the real
// scanner's tree walk, .ndignore rules and track identity, but never writes to the DataStore,
// enqueues artwork, touches playlists or triggers plugin work.
func PreviewLibrary(ctx context.Context, ds model.DataStore, libraryID int, opts PreviewOptions) (*PreviewReport, error) {
	if opts.Mode == "" {
		opts.Mode = PreviewModeFull
	}
	if opts.Mode != PreviewModeFull && opts.Mode != PreviewModeQuick {
		return nil, fmt.Errorf("invalid preview mode %q, want %q or %q", opts.Mode, PreviewModeFull, PreviewModeQuick)
	}
	if opts.SampleLimit < 0 {
		return nil, fmt.Errorf("sample limit must be non-negative, got %d", opts.SampleLimit)
	}
	if opts.SampleLimit == 0 {
		opts.SampleLimit = defaultPreviewSampleLimit
	}

	lib, err := ds.Library().Get(ctx, libraryID)
	if err != nil {
		return nil, fmt.Errorf("loading library %d: %w", libraryID, err)
	}

	// A preview never begins a scan in the DB; only mirror the full/quick flag the identity
	// helpers read, so classifications match the requested scan mode exactly.
	previewLib := *lib
	previewLib.FullScanInProgress = opts.Mode == PreviewModeFull
	job, err := newScanJob(ctx, ds, previewLib, opts.Mode == PreviewModeFull, nil)
	if err != nil {
		return nil, err
	}

	p := &previewRun{
		ctx:        ctx,
		ds:         ds,
		job:        job,
		lib:        previewLib,
		opts:       opts,
		walked:     make(map[string]*folderEntry),
		dbByPath:   make(map[string]model.MediaFile),
		planByPath: make(map[string]model.MediaFile),
		// Folders the walk reached (all of them) and the ones whose tags were actually read.
		walkedFolderIDs:    make(map[string]struct{}),
		processedFolderIDs: make(map[string]struct{}),
		report: &PreviewReport{
			SchemaVersion: previewSchemaVersion,
			ReadOnly:      true,
			LibraryID:     previewLib.ID,
			LibraryName:   previewLib.Name,
			Mode:          opts.Mode,
			Notice:        PreviewNotice,
			Samples:       PreviewSamples{},
		},
	}
	if err := p.collectFolders(); err != nil {
		return nil, err
	}
	if opts.afterFoldersWalked != nil {
		opts.afterFoldersWalked()
	}
	p.detectDrift()
	p.classify()
	return p.report, nil
}

type previewRun struct {
	ctx        context.Context //nolint:containedctx // preview runs under one request-scoped context
	ds         model.DataStore
	job        *scanJob
	lib        model.Library
	opts       PreviewOptions
	walked     map[string]*folderEntry
	dbByPath   map[string]model.MediaFile
	planByPath map[string]model.MediaFile

	walkedFolderIDs    map[string]struct{} // every folder the walk reached
	processedFolderIDs map[string]struct{} // folders whose tags were (re)read
	baselineSignatures map[string]folderSignature

	added   []model.MediaFile
	updated []model.MediaFile
	missing []model.MediaFile
	moved   []MoveMatch
	report  *PreviewReport
}

// collectFolders walks the library exactly like phase 1 and classifies every folder against the
// DB using the same helpers. All state stays in memory.
func (p *previewRun) collectFolders() error {
	outputChan, err := walkDirTree(p.ctx, p.job)
	if err != nil {
		return err
	}

	var audioSeen, foldersSeen int
	for entry := range pl.ReadOrDone(p.ctx, outputChan) {
		foldersSeen++
		audioSeen += len(entry.audioFiles)
		p.walked[entry.path] = entry
		p.walkedFolderIDs[entry.id] = struct{}{}

		// In a quick preview the same hash gate decides which folders change; a full preview
		// processes every folder.
		if p.opts.Mode == PreviewModeQuick && !entry.isOutdated() {
			if err := p.loadDBTracks(entry.id); err != nil {
				return err
			}
			continue
		}
		p.processedFolderIDs[entry.id] = struct{}{}
		if err := p.processFolder(entry); err != nil {
			log.Warn(p.ctx, "Preview: skipping folder", "folder", entry.path, err)
		}
	}
	if p.ctx.Err() != nil {
		return p.ctx.Err()
	}

	if err := p.collectUnvisitedFolders(); err != nil {
		return err
	}

	// Baseline for drift detection, captured before any post-walk mutation could happen.
	p.baselineSignatures = make(map[string]folderSignature, len(p.walked))
	for folderPath, entry := range p.walked {
		p.baselineSignatures[folderPath] = p.signature(entry)
	}

	p.report.Totals = PreviewTotals{AudioFilesSeen: audioSeen, FoldersSeen: foldersSeen}
	return nil
}

func (p *previewRun) loadDBTracks(folderID string) error {
	cursor, err := p.ds.MediaFile().GetCursor(p.ctx, model.QueryOptions{
		Filters: sqlb.And{sqlb.Eq{"folder_id": folderID}},
	})
	if err != nil {
		return fmt.Errorf("loading mediafiles for folder %s: %w", folderID, err)
	}
	for mf, err := range cursor {
		if err != nil {
			return err
		}
		p.dbByPath[mf.Path] = mf
	}
	return nil
}

func (p *previewRun) processFolder(entry *folderEntry) error {
	if err := p.loadDBTracks(entry.id); err != nil {
		return err
	}
	dbTracks := make(map[string]*model.MediaFile)
	for _, mf := range p.dbByPath {
		if mf.FolderID == entry.id {
			cp := mf
			dbTracks[mf.Path] = &cp
		}
	}

	filesToImport, err := planFolderFiles(p.ctx, entry, dbTracks)
	if err != nil {
		return err
	}
	if len(filesToImport) > 0 {
		if err := readTagsFromFiles(p.ctx, entry, filesToImport); err != nil {
			return err
		}
	}
	for _, track := range entry.tracks {
		p.planByPath[track.Path] = track
	}
	return nil
}

// collectUnvisitedFolders mirrors phase 1's finalize: folders present in the DB but never walked
// (deleted or ignored since the last scan) contribute their tracks as missing candidates.
func (p *previewRun) collectUnvisitedFolders() error {
	// Folders the walk reached are classified from the on-disk result; only the rest use lastUpdates.
	for folderID := range p.walkedFolderIDs {
		delete(p.job.lastUpdates, folderID)
	}
	unvisitedFolderIDs := slices.Collect(maps.Keys(p.job.lastUpdates))
	if len(unvisitedFolderIDs) == 0 {
		return nil
	}
	cursor, err := p.ds.MediaFile().GetCursor(p.ctx, model.QueryOptions{
		Filters: sqlb.And{sqlb.Eq{"folder_id": unvisitedFolderIDs}},
	})
	if err != nil {
		return fmt.Errorf("loading tracks from unvisited folders: %w", err)
	}
	for mf, err := range cursor {
		if err != nil {
			return err
		}
		p.dbByPath[mf.Path] = mf
	}
	return nil
}

// folderSignature captures the parts of a walked folder that can change on disk: the directory's
// own modtime and its non-ignored entries. Two equal signatures mean the folder did not change.
type folderSignature struct {
	dirModTime time.Time
	entryNames string
}

// detectDrift re-stats every walked folder and compares it with the signature captured at the end
// of the walk. A difference means the tree changed while the preview ran, so the report may be
// stale; changes made before the preview started are part of the result, not drift.
func (p *previewRun) detectDrift() {
	for _, folderPath := range p.sortedWalkedPaths() {
		info, err := fs.Stat(p.job.fs, folderPath)
		if err != nil {
			p.addDrift(PreviewDrift{Kind: driftRemoved, Path: folderPath})
			continue
		}
		// A fresh checker with the full ancestor chain reproduces the ignore state the walk saw.
		checker := newIgnoreChecker(p.job.fs)
		_ = checker.PushAllParents(p.ctx, folderPath)
		names, err := p.readEntryNames(folderPath, checker)
		if err != nil {
			p.addDrift(PreviewDrift{Kind: driftRemoved, Path: folderPath})
			continue
		}
		current := folderSignature{dirModTime: info.ModTime(), entryNames: strings.Join(names, "\n")}
		if current != p.baselineSignatures[folderPath] {
			p.addDrift(PreviewDrift{Kind: driftModified, Path: folderPath})
		}
	}
	p.report.Stale = len(p.report.StaleChanges) > 0
}

func (p *previewRun) signature(entry *folderEntry) folderSignature {
	return folderSignature{dirModTime: entry.dirStatTime, entryNames: strings.Join(entry.entryNames, "\n")}
}

func (p *previewRun) addDrift(change PreviewDrift) {
	if len(p.report.StaleChanges) >= maxPreviewStaleChanges {
		return
	}
	p.report.StaleChanges = append(p.report.StaleChanges, change)
}

// readEntryNames returns the folder's entry names after applying the same ignore rules as the
// walk, so an ignored entry cannot masquerade as drift. The caller owns the checker's pattern stack.
func (p *previewRun) readEntryNames(folderPath string, checker *IgnoreChecker) ([]string, error) {
	dir, err := p.job.fs.Open(folderPath)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	readDir, ok := dir.(fs.ReadDirFile)
	if !ok {
		return nil, fmt.Errorf("%s is not a directory", folderPath)
	}
	entries, err := readDir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		entryPath := path.Join(folderPath, e.Name())
		if checker.ShouldIgnore(p.ctx, entryPath) {
			continue
		}
		isDir, err := isDirOrSymlinkToDir(p.job.fs, folderPath, e)
		if err != nil {
			continue
		}
		// Mirror loadDir: dot entries and special directories never make it into the snapshot.
		if isIgnoredEntry(e.Name(), isDir) {
			continue
		}
		if !isDir {
			if _, ok := resolveEntryName(p.ctx, p.job.fs, folderPath, e); !ok {
				continue
			}
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// classify turns the in-memory walk result into the four preview categories, reusing phase 2's
// PID grouping and identity rules for move detection.
func (p *previewRun) classify() {
	var dbMissing, dbPresent model.MediaFiles
	for _, mf := range p.dbByPath {
		if mf.LibraryID != p.lib.ID {
			continue
		}
		if mf.Missing {
			dbMissing = append(dbMissing, mf)
		} else {
			dbPresent = append(dbPresent, mf)
		}
	}

	// On-disk tracks with no present DB row are either new files or the destination of a move.
	var newCandidates model.MediaFiles
	for filePath, planned := range p.planByPath {
		if _, present := p.dbByPath[filePath]; !present {
			newCandidates = append(newCandidates, planned)
		}
	}

	// Present DB rows the walk did not find are missing candidates, including files now ignored.
	// Rows in folders the walk reached but a quick preview skipped as up-to-date stay unchanged.
	var freshMissing model.MediaFiles
	for _, mf := range dbPresent {
		if _, seen := p.planByPath[mf.Path]; seen {
			continue
		}
		if _, walked := p.walkedFolderIDs[mf.FolderID]; walked {
			if _, processed := p.processedFolderIDs[mf.FolderID]; !processed {
				continue
			}
		}
		freshMissing = append(freshMissing, mf)
	}

	// Mirror GetMissingAndMatching: a pre-existing missing row is also a move source whenever its
	// PID group contains a track the walk found on disk in a new place.
	missingSources := append(slices.Clone(dbMissing), freshMissing...)

	missingByPID := groupByPID(missingSources)
	matchedByPID := groupByPID(newCandidates)
	matchedPIDSeen := map[string]struct{}{}

	var moved []MoveMatch
	var unmatchedMissing, unmatchedMatched model.MediaFiles
	for pid, missingGroup := range missingByPID {
		matchedGroup := matchedByPID[pid]
		if len(matchedGroup) == 0 {
			unmatchedMissing = append(unmatchedMissing, missingGroup...)
			continue
		}
		matchedPIDSeen[pid] = struct{}{}
		pairs, remainingMissing, remainingMatched := selectMovePairs(missingGroup, matchedGroup)
		moved = append(moved, pairs...)
		unmatchedMissing = append(unmatchedMissing, remainingMissing...)
		unmatchedMatched = append(unmatchedMatched, remainingMatched...)
	}
	for pid, group := range matchedByPID {
		if _, ok := matchedPIDSeen[pid]; !ok {
			unmatchedMatched = append(unmatchedMatched, group...)
		}
	}
	// Tracks without a PID never enter the PID maps, so add them to their final buckets once.
	unmatchedMissing = append(unmatchedMissing, filterEmptyPID(missingSources)...)
	unmatchedMatched = append(unmatchedMatched, filterEmptyPID(newCandidates)...)

	p.moved = moved
	p.added = dedupMediaFiles(unmatchedMatched)
	p.missing = dedupMediaFiles(unmatchedMissing)
	p.updated = p.classifyUpdates()

	p.fillReport()
}

// classifyUpdates reports same-path present rows whose re-read tags differ from the stored row.
func (p *previewRun) classifyUpdates() model.MediaFiles {
	var updated model.MediaFiles
	for filePath, planned := range p.planByPath {
		stored, ok := p.dbByPath[filePath]
		if !ok || stored.Missing {
			continue
		}
		if !planned.Equals(stored) {
			updated = append(updated, planned)
		}
	}
	return updated
}

func groupByPID(tracks model.MediaFiles) map[string]model.MediaFiles {
	groups := map[string]model.MediaFiles{}
	for _, mf := range tracks {
		if mf.PID == "" {
			continue
		}
		groups[mf.PID] = append(groups[mf.PID], mf)
	}
	return groups
}

func filterEmptyPID(tracks model.MediaFiles) model.MediaFiles {
	var result model.MediaFiles
	for _, mf := range tracks {
		if mf.PID == "" {
			result = append(result, mf)
		}
	}
	return result
}

func dedupMediaFiles(tracks model.MediaFiles) model.MediaFiles {
	seen := map[string]struct{}{}
	var result model.MediaFiles
	for _, mf := range tracks {
		if _, ok := seen[mf.ID]; ok {
			continue
		}
		seen[mf.ID] = struct{}{}
		result = append(result, mf)
	}
	return result
}

func (p *previewRun) sortedWalkedPaths() []string {
	paths := slices.Collect(maps.Keys(p.walked))
	sort.Strings(paths)
	return paths
}

func (p *previewRun) fillReport() {
	sort.Slice(p.added, func(i, j int) bool { return p.added[i].Path < p.added[j].Path })
	sort.Slice(p.updated, func(i, j int) bool { return p.updated[i].Path < p.updated[j].Path })
	sort.Slice(p.missing, func(i, j int) bool { return p.missing[i].Path < p.missing[j].Path })
	sort.Slice(p.moved, func(i, j int) bool { return p.moved[i].Missing.Path < p.moved[j].Missing.Path })

	r := p.report
	r.Counts = PreviewCounts{
		Added:   len(p.added),
		Updated: len(p.updated),
		Moved:   len(p.moved),
		Missing: len(p.missing),
	}

	limit := p.opts.SampleLimit
	r.Samples.Added = capSamples(p.added, limit)
	r.Samples.Updated = capSamples(p.updated, limit)
	r.Samples.Missing = capSamples(p.missing, limit)
	r.Samples.Moved = capMoves(p.moved, limit)
}

func capSamples(tracks model.MediaFiles, limit int) []PreviewSample {
	samples := make([]PreviewSample, 0, min(limit, len(tracks)))
	for _, mf := range tracks {
		if len(samples) >= limit {
			break
		}
		samples = append(samples, PreviewSample{Path: mf.Path, Title: mf.Title, Album: mf.Album, Artist: mf.Artist})
	}
	return samples
}

func capMoves(moves []MoveMatch, limit int) []PreviewMove {
	samples := make([]PreviewMove, 0, min(limit, len(moves)))
	for _, move := range moves {
		if len(samples) >= limit {
			break
		}
		sample := PreviewSample{
			Path:   move.Target.Path,
			Title:  move.Target.Title,
			Album:  move.Target.Album,
			Artist: move.Target.Artist,
		}
		samples = append(samples, PreviewMove{
			PreviewSample: sample,
			OldPath:       move.Missing.Path,
			Match:         move.Match,
		})
	}
	return samples
}

// ResolveLibrary accepts a library ID or its name and returns the matching library.
func ResolveLibrary(ctx context.Context, ds model.DataStore, ref string) (model.Library, error) {
	var byID, byName *model.Library
	if id, err := parseLibraryID(ref); err == nil {
		if lib, err := ds.Library().Get(ctx, id); err == nil {
			byID = lib
		}
	}
	libs, err := ds.Library().GetAll(ctx)
	if err != nil {
		return model.Library{}, fmt.Errorf("listing libraries: %w", err)
	}
	for i := range libs {
		if libs[i].Name == ref {
			lib := libs[i]
			byName = &lib
			break
		}
	}
	switch {
	case byID != nil:
		return *byID, nil
	case byName != nil:
		return *byName, nil
	default:
		return model.Library{}, fmt.Errorf("no library matches %q (use its ID or name)", ref)
	}
}

func parseLibraryID(ref string) (int, error) {
	id, err := strconv.Atoi(ref)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("not a library id: %q", ref)
	}
	return id, nil
}
