package nativeapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/navidrome/navidrome/core/playlists"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
)

// previewRulesRequest accepts either a bare criteria document (the same JSON kept in
// playlist.rules) or an envelope {"rules": <criteria>, "sampleSize": n}.
type previewRulesRequest struct {
	Rules       json.RawMessage `json:"rules"`
	SampleSize  int             `json:"sampleSize"`
	SampleLimit int             `json:"sampleLimit"`
}

// previewPlaylistRules handles POST /api/playlist/preview: a read-only rule preview for rules the
// user is still editing, so no playlist needs to exist or be saved.
func previewPlaylistRules(svc playlists.Playlists) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writePreviewError(w, r, err)
			return
		}

		payload := previewRulesRequest{}
		// A malformed envelope is ignored here: if the body is a bare criteria the criteria
		// unmarshal below reports the parse error with the same wording as saving would.
		_ = json.Unmarshal(body, &payload)

		ruleJSON := body
		if len(payload.Rules) > 0 {
			ruleJSON = payload.Rules
		}
		sampleSize := payload.SampleSize
		if sampleSize == 0 {
			sampleSize = payload.SampleLimit
		}
		if q := r.URL.Query().Get("sampleSize"); q != "" {
			if n, err := strconv.Atoi(q); err == nil && n > 0 {
				sampleSize = n
			}
		}

		preview, err := svc.PreviewRulesJSON(r.Context(), ruleJSON, sampleSize)
		if err != nil {
			writePreviewError(w, r, err)
			return
		}
		writePreviewJSON(r.Context(), w, http.StatusOK, preview)
	}
}

// previewExistingPlaylist handles GET /api/playlist/{id}/preview for a saved smart playlist.
func previewExistingPlaylist(svc playlists.Playlists) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		playlistID := chi.URLParam(r, "id")
		sampleSize := 0
		if q := r.URL.Query().Get("sampleSize"); q != "" {
			if n, err := strconv.Atoi(q); err == nil && n > 0 {
				sampleSize = n
			}
		}
		preview, err := svc.PreviewPlaylist(r.Context(), playlistID, sampleSize)
		if err != nil {
			writePreviewError(w, r, err)
			return
		}
		writePreviewJSON(r.Context(), w, http.StatusOK, preview)
	}
}

func writePreviewJSON(ctx context.Context, w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Error(ctx, "Error writing playlist rule preview response", err)
	}
}

// writePreviewError maps preview failures to JSON errors that carry the rule location, so clients
// can point at the offending condition instead of guessing.
func writePreviewError(w http.ResponseWriter, r *http.Request, err error) {
	if locationErr, ok := errors.AsType[*model.CriteriaLocationError](err); ok {
		writePreviewJSON(r.Context(), w, http.StatusBadRequest, map[string]any{
			"error": err.Error(),
			"path":  locationErr.Path,
			"field": locationErr.Field,
		})
		return
	}

	var costErr *model.PlaylistPreviewCostError
	if errors.As(err, &costErr) || errors.Is(err, model.ErrPlaylistPreviewTooComplex) {
		body := map[string]any{"error": err.Error()}
		if costErr != nil {
			body["limit"] = costErr.Limit
			body["conditionCount"] = costErr.ConditionCount
		}
		writePreviewJSON(r.Context(), w, http.StatusBadRequest, body)
		return
	}

	switch {
	case errors.Is(err, model.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, model.ErrNotAuthorized):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, model.ErrValidation):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		log.Error(r.Context(), "Error evaluating smart playlist rule preview", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
