package nativeapi

import (
	"net/http"

	"github.com/deluan/rest"
	"github.com/go-chi/chi/v5"
	"github.com/navidrome/navidrome/core/artwork"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/server"
)

// batchCoverArtPayload is the JSON body of POST /coverart/batch. IDs are media file IDs and
// size is the target edge length in pixels; square asks for a center-cropped square.
type batchCoverArtPayload struct {
	IDs    []string `json:"ids"`
	Size   int      `json:"size"`
	Square bool     `json:"square"`
}

// maxBatchCoverArtBody allows MaxBatchCoverArtIDs UUID-like IDs with room for the other fields.
const maxBatchCoverArtBody = 1 << 16

func (api *Router) addCoverArtRoute(r chi.Router) {
	r.Post("/coverart/batch", batchCoverArtHandler(api.coverArt))
}

func batchCoverArtHandler(svc artwork.BatchCoverArt) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var payload batchCoverArtPayload
		if !server.DecodeJSONBody(w, r, maxBatchCoverArtBody, &payload) {
			return
		}
		if len(payload.IDs) == 0 {
			http.Error(w, "ids must not be empty", http.StatusBadRequest)
			return
		}
		if len(payload.IDs) > artwork.MaxBatchCoverArtIDs {
			http.Error(w, "too many ids", http.StatusBadRequest)
			return
		}
		if payload.Size < 0 || payload.Size > artwork.MaxBatchCoverArtSize {
			http.Error(w, "size out of range", http.StatusBadRequest)
			return
		}

		items, err := svc.Resolve(r.Context(), artwork.BatchCoverArtRequest{
			IDs:    payload.IDs,
			Size:   payload.Size,
			Square: payload.Square,
		})
		if err != nil {
			log.Error(r.Context(), "Batch cover art resolution failed", err)
			http.Error(w, "Error resolving cover art", http.StatusInternalServerError)
			return
		}
		if err := rest.RespondWithJSON(w, http.StatusOK, items); err != nil {
			log.Error(r.Context(), "Error writing batch cover art response", err)
		}
	}
}
