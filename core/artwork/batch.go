package artwork

import (
	"context"

	"github.com/navidrome/navidrome/core/publicurl"
	"github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/utils/slice"
)

// MaxBatchCoverArtIDs bounds one batch request, so a single call cannot turn into an
// unbounded IN-list or response.
const MaxBatchCoverArtIDs = 100

// MaxBatchCoverArtSize is the upper bound on the requested target edge length; larger
// values only burn resize memory for no benefit.
const MaxBatchCoverArtSize = 2000

// BatchCoverArtRequest is one authenticated batch cover resolution request. The track IDs
// are user-visible media file IDs, resolved against the caller's library grants.
type BatchCoverArtRequest struct {
	IDs    []string
	Size   int
	Square bool
}

// BatchCoverArtItem is one input-position result: either CoverArtID and URL are set, or
// Error states why this position resolved to nothing.
type BatchCoverArtItem struct {
	ID         string `json:"id"`
	CoverArtID string `json:"coverArtId,omitempty"`
	URL        string `json:"url,omitempty"`
	Error      string `json:"error,omitempty"`
}

// BatchCoverArt resolves many track cover identities in one call, deduping the work by
// the underlying artwork identity rather than by input position: an album's worth of tracks
// that fall back to the same album cover resolves and signs that cover exactly once.
type BatchCoverArt interface {
	Resolve(ctx context.Context, req BatchCoverArtRequest) ([]BatchCoverArtItem, error)
}

// CoverArtURLBuilder mints the cacheable, tokenized URL a client fetches the bytes from.
// It is a seam so tests can count how many distinct identities were signed without a
// running HTTP server or JWT secret.
type CoverArtURLBuilder func(ctx context.Context, artID model.ArtworkID, size int, square bool) string

// NewBatchCoverArt builds the batch resolver, signing cacheable URLs through the public
// image endpoint.
func NewBatchCoverArt(ds model.DataStore) BatchCoverArt {
	return NewBatchCoverArtWithURLBuilder(ds, publicurl.ImageURLOpts)
}

// NewBatchCoverArtWithURLBuilder injects the URL signer, so tests can count distinct
// identities without a running HTTP server or JWT secret.
func NewBatchCoverArtWithURLBuilder(ds model.DataStore, buildURL CoverArtURLBuilder) BatchCoverArt {
	if buildURL == nil {
		buildURL = publicurl.ImageURLOpts
	}
	return &batchCoverArt{ds: ds, buildURL: buildURL}
}

type batchCoverArt struct {
	ds       model.DataStore
	buildURL CoverArtURLBuilder
}

// Resolve performs one library-filtered read for every requested ID, then signs one URL per
// distinct artwork identity. It never opens or copies image bytes: the returned URLs point at
// the existing image endpoint, which owns byte serving and its own resize cache.
func (b *batchCoverArt) Resolve(ctx context.Context, req BatchCoverArtRequest) ([]BatchCoverArtItem, error) {
	items := make([]BatchCoverArtItem, len(req.IDs))
	for i, id := range req.IDs {
		items[i].ID = id
	}
	if len(req.IDs) == 0 {
		return items, nil
	}

	// One IN-list query; the repository's library filter hides tracks outside the caller's
	// grants, so they are indistinguishable from IDs that do not exist.
	tracks, err := b.ds.MediaFile().GetAll(ctx, model.QueryOptions{Filters: sqlb.Eq{"media_file.id": req.IDs}})
	if err != nil {
		return nil, err
	}
	byID := slice.ToMap(tracks, func(mf model.MediaFile) (string, model.MediaFile) { return mf.ID, mf })

	// Keyed on the resolved artwork identity, so every track sharing one base image signs a
	// single URL even when the same identity appears in several input positions.
	urls := map[string]string{}
	for i, id := range req.IDs {
		mf, ok := byID[id]
		if !ok {
			// Same opaque outcome for an unknown ID and one the caller may not see, so the
			// response cannot be used to probe for IDs in other libraries.
			items[i].Error = "not_found"
			continue
		}
		artID := mf.CoverArtID()
		key := artID.String()
		url, signed := urls[key]
		if !signed {
			url = b.buildURL(ctx, artID, req.Size, req.Square)
			urls[key] = url
		}
		items[i].CoverArtID = key
		items[i].URL = url
	}
	return items, nil
}
