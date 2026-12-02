package playlists

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/criteria"
)

// PreviewRules evaluates an already parsed smart playlist rule without persisting anything.
func (s *playlists) PreviewRules(ctx context.Context, rules *criteria.Criteria, sampleSize int) (*model.PlaylistRulePreview, error) {
	return s.ds.Playlist().PreviewRules(ctx, rules, model.PlaylistPreviewOptions{SampleSize: sampleSize})
}

// PreviewRulesJSON parses the same rule document stored in a playlist's rules field and previews it.
// JSON structural errors are wrapped as locatable criteria errors.
func (s *playlists) PreviewRulesJSON(ctx context.Context, data []byte, sampleSize int) (*model.PlaylistRulePreview, error) {
	var rules criteria.Criteria
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, &model.CriteriaLocationError{Path: "rules", Err: err}
	}
	return s.PreviewRules(ctx, &rules, sampleSize)
}

// PreviewPlaylist previews the rules of an existing playlist visible to the current user. The
// stored rules are normalized exactly as the formal refresh does, so relative inPlaylist paths
// resolve against the playlist's own path.
func (s *playlists) PreviewPlaylist(ctx context.Context, playlistID string, sampleSize int) (*model.PlaylistRulePreview, error) {
	pls, err := s.ds.Playlist().Get(ctx, playlistID)
	if err != nil {
		return nil, err
	}
	if !pls.IsSmartPlaylist() {
		return nil, fmt.Errorf("%w: playlist %s is not a smart playlist", model.ErrValidation, playlistID)
	}
	return s.PreviewRules(ctx, pls.NormalizedRules(), sampleSize)
}
