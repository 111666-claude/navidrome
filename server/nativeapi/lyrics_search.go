package nativeapi

import (
	"errors"
	"net/http"

	"github.com/deluan/rest"
	"github.com/go-chi/chi/v5"
	"github.com/navidrome/navidrome/conf"
	. "github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/utils/req"
)

// lyricsSearchResponse is the native API contract for lyrics search: each hit carries the track
// and the snippet that explains why it matched, so clients can show the matching line.
type lyricsSearchResponse struct {
	Query string                     `json:"query"`
	Data  []model.LyricsSearchResult `json:"data"`
}

// searchLyrics serves GET /api/searchLyrics?query=...&songCount=...&songOffset=...&library_id=...
// It returns an empty list when Search.Lyrics is off, so disabled mode changes no other search.
func (api *Router) searchLyrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := req.Params(r)
	query, err := p.String("query")
	if err != nil || query == "" {
		http.Error(w, "missing required query parameter", http.StatusBadRequest)
		return
	}

	options := model.QueryOptions{
		Max:    p.IntOr("songCount", 20),
		Offset: p.IntOr("songOffset", 0),
	}
	// library_id is optional and repeatable, mirroring the musicFolderId filter of search3.
	if libraryIDs, intsErr := p.Ints("library_id"); intsErr == nil && len(libraryIDs) > 0 {
		options.Filters = Eq{"library_id": libraryIDs}
	}

	results, err := api.ds.MediaFile().SearchLyrics(ctx, query, options)
	if err != nil {
		if errors.Is(err, rest.ErrPermissionDenied) {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		log.Error(ctx, "Error searching lyrics", "query", query, err)
		http.Error(w, "lyrics search failed", http.StatusInternalServerError)
		return
	}
	if results == nil {
		results = []model.LyricsSearchResult{}
	}
	if err := rest.RespondWithJSON(w, http.StatusOK, lyricsSearchResponse{Query: query, Data: results}); err != nil {
		log.Error(ctx, "Error writing lyrics search response", err)
	}
}

// addLyricsSearchRoute registers the lyrics search endpoint only while the optional index is on.
func (api *Router) addLyricsSearchRoute(r chi.Router) {
	if !conf.Server().Search.Lyrics {
		return
	}
	r.Get("/searchLyrics", api.searchLyrics)
}
