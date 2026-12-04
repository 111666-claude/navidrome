package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/scanner"
	"github.com/spf13/cobra"
)

var (
	previewLibraryRef  string
	previewFormat      string
	previewSampleLimit int
	previewMode        string
)

func init() {
	scanPreviewCmd.Flags().StringVar(&previewLibraryRef, "library", "", "library ID or name (required)")
	scanPreviewCmd.Flags().StringVar(&previewFormat, "format", "json", "output format [supported values: json, text]")
	scanPreviewCmd.Flags().IntVar(&previewSampleLimit, "sample-limit", 10, "maximum samples per category")
	scanPreviewCmd.Flags().StringVar(&previewMode, "mode", string(scanner.PreviewModeFull),
		fmt.Sprintf("preview mode [%s, %s]", scanner.PreviewModeFull, scanner.PreviewModeQuick))
	scanCmd.AddCommand(scanPreviewCmd)
}

var scanPreviewCmd = &cobra.Command{
	Use:   "preview",
	Short: "Preview a library scan without writing anything",
	Long: "Walks one library with the real scanner's ignore and identity rules and reports how many " +
		"tracks would be added, updated, moved or marked missing, with capped samples. The preview is " +
		"read-only: it never changes media records, artwork, playlists or plugin state.",
	Run: func(cmd *cobra.Command, _ []string) {
		runScanPreview(cmd.Context())
	},
}

func runScanPreview(ctx context.Context) {
	if previewLibraryRef == "" {
		log.Fatal(ctx, "--library is required (library ID or name)")
	}
	if previewFormat != "json" && previewFormat != "text" {
		log.Fatal(ctx, "Invalid output format. Must be one of json, text", "format", previewFormat)
	}

	ds, ctx := getAdminContext(ctx)
	lib, err := scanner.ResolveLibrary(ctx, ds, previewLibraryRef)
	if err != nil {
		log.Fatal(ctx, "Failed to resolve library", err)
	}

	report, err := scanner.PreviewLibrary(ctx, ds, lib.ID, scanner.PreviewOptions{
		Mode:        scanner.PreviewMode(previewMode),
		SampleLimit: previewSampleLimit,
	})
	if err != nil {
		log.Fatal(ctx, "Scan preview failed", err)
	}

	if previewFormat == "json" {
		err = writePreviewJSON(os.Stdout, report)
	} else {
		err = writePreviewText(os.Stdout, report)
	}
	if err != nil {
		log.Fatal(ctx, "Failed to write preview", err)
	}
}

func writePreviewJSON(w io.Writer, report *scanner.PreviewReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func writePreviewText(w io.Writer, report *scanner.PreviewReport) error {
	fmt.Fprintf(w, "Scan preview for library %q (%d), mode %s\n", report.LibraryName, report.LibraryID, report.Mode)
	fmt.Fprintf(w, "Audio files seen: %d (folders: %d)\n", report.Totals.AudioFilesSeen, report.Totals.FoldersSeen)
	fmt.Fprintf(w, "Added:   %d\n", report.Counts.Added)
	fmt.Fprintf(w, "Updated: %d\n", report.Counts.Updated)
	fmt.Fprintf(w, "Moved:   %d\n", report.Counts.Moved)
	fmt.Fprintf(w, "Missing: %d\n", report.Counts.Missing)

	writeSamples := func(label string, samples []scanner.PreviewSample) {
		if len(samples) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s samples:\n", label)
		for _, sample := range samples {
			fmt.Fprintf(w, "  - %s\n", sample.Path)
		}
	}
	writeSamples("Added", report.Samples.Added)
	writeSamples("Updated", report.Samples.Updated)
	writeSamples("Missing", report.Samples.Missing)
	if len(report.Samples.Moved) > 0 {
		fmt.Fprintln(w, "\nMoved samples:")
		for _, move := range report.Samples.Moved {
			fmt.Fprintf(w, "  - %s -> %s (%s)\n", move.OldPath, move.Path, move.Match)
		}
	}

	if report.Stale {
		fmt.Fprintf(w, "\nWARNING: the tree changed during the preview (%d changed folder(s)); the result may be outdated. Re-run the preview before scanning.\n",
			len(report.StaleChanges))
	}
	fmt.Fprintf(w, "\n%s\n", report.Notice)
	return nil
}
