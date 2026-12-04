package nativeapi

import (
	"net/http"
	"strconv"

	"github.com/deluan/rest"
	"github.com/go-chi/chi/v5"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/scanner"
)

func (api *Router) addScanPreviewRoute(r chi.Router) {
	r.Get("/scan/preview", api.scanPreview())
}

// scanPreview answers the read-only scan preview. It only reads the library and the database;
// no repository write path is reachable from scanner.PreviewLibrary.
func (api *Router) scanPreview() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		libraryID, err := strconv.Atoi(r.URL.Query().Get("libraryId"))
		if err != nil || libraryID <= 0 {
			http.Error(w, "libraryId query parameter is required and must be a positive integer", http.StatusBadRequest)
			return
		}

		opts := scanner.PreviewOptions{Mode: scanner.PreviewModeFull}
		if mode := r.URL.Query().Get("mode"); mode != "" {
			opts.Mode = scanner.PreviewMode(mode)
		}
		if raw := r.URL.Query().Get("sampleLimit"); raw != "" {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit < 0 {
				http.Error(w, "sampleLimit must be a non-negative integer", http.StatusBadRequest)
				return
			}
			opts.SampleLimit = limit
		}

		report, err := scanner.PreviewLibrary(ctx, api.ds, libraryID, opts)
		if err != nil {
			log.Error(ctx, "Error running scan preview", "libraryId", libraryID, err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if err := rest.RespondWithJSON(w, http.StatusOK, report); err != nil {
			log.Error(ctx, "Error writing scan preview response", err)
		}
	}
}
