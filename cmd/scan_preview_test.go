package cmd

import (
	"bytes"
	"strings"

	"github.com/navidrome/navidrome/scanner"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func sampleReport() *scanner.PreviewReport {
	movedSample := scanner.PreviewSample{Path: "Artist/Here.mp3", Title: "Here"}
	return &scanner.PreviewReport{
		SchemaVersion: 1,
		ReadOnly:      true,
		LibraryID:     7,
		LibraryName:   "Vinyl",
		Mode:          scanner.PreviewModeFull,
		Counts:        scanner.PreviewCounts{Added: 1, Updated: 2, Moved: 3, Missing: 4},
		Samples: scanner.PreviewSamples{
			Added:   []scanner.PreviewSample{{Path: "Artist/New.mp3", Title: "New"}},
			Updated: []scanner.PreviewSample{{Path: "Artist/Updated.mp3", Title: "Updated"}},
			Missing: []scanner.PreviewSample{{Path: "Artist/Gone.mp3", Title: "Gone"}},
			Moved: []scanner.PreviewMove{{
				PreviewSample: movedSample,
				OldPath:       "Artist/There.mp3",
				Match:         scanner.MoveMatchExact,
			}},
		},
		Totals: scanner.PreviewTotals{AudioFilesSeen: 42, FoldersSeen: 9},
		Notice: scanner.PreviewNotice,
	}
}

var _ = Describe("writePreviewJSON", func() {
	It("renders the report envelope and counts", func() {
		var buf bytes.Buffer
		Expect(writePreviewJSON(&buf, sampleReport())).To(Succeed())

		text := buf.String()
		Expect(text).To(ContainSubstring(`"schemaVersion": 1`))
		Expect(text).To(ContainSubstring(`"readOnly": true`))
		Expect(text).To(ContainSubstring(`"libraryId": 7`))
		Expect(text).To(ContainSubstring(`"added": 1`))
		Expect(text).To(ContainSubstring(`"moved": 3`))
		Expect(text).To(ContainSubstring(`"audioFilesSeen": 42`))
		Expect(text).To(ContainSubstring(`"oldPath": "Artist/There.mp3"`))
		Expect(text).To(ContainSubstring(`"match": "exact"`))
	})
})

var _ = Describe("writePreviewText", func() {
	It("renders aligned counts and sample sections", func() {
		var buf bytes.Buffer
		Expect(writePreviewText(&buf, sampleReport())).To(Succeed())

		text := buf.String()
		for _, line := range []string{
			"Added:   1",
			"Updated: 2",
			"Moved:   3",
			"Missing: 4",
			"Audio files seen: 42 (folders: 9)",
			"Artist/There.mp3 -> Artist/Here.mp3 (exact)",
		} {
			Expect(text).To(ContainSubstring(line))
		}
	})

	It("warns when the report is stale", func() {
		report := sampleReport()
		report.Stale = true
		report.StaleChanges = []scanner.PreviewDrift{{Kind: "modified", Path: "Artist"}}

		var buf bytes.Buffer
		Expect(writePreviewText(&buf, report)).To(Succeed())
		Expect(buf.String()).To(ContainSubstring("WARNING: the tree changed"))
	})

	It("omits empty sample sections", func() {
		report := sampleReport()
		report.Samples = scanner.PreviewSamples{}

		var buf bytes.Buffer
		Expect(writePreviewText(&buf, report)).To(Succeed())
		Expect(strings.Count(buf.String(), "samples:")).To(BeZero())
	})
})
