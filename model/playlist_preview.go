package model

import (
	"errors"
	"fmt"
)

// PlaylistPreviewOptions controls a read-only smart playlist rule preview.
type PlaylistPreviewOptions struct {
	// SampleSize is the maximum number of tracks returned in Sample. Zero uses the server default.
	SampleSize int
	// MaxConditions caps how many top-level condition statistics are evaluated. Zero uses the
	// configured SmartPlaylistPreviewMaxConditions.
	MaxConditions int
}

// PlaylistConditionStat is the number of tracks in the current user's visible library that match
// one top-level condition of the previewed rule.
type PlaylistConditionStat struct {
	Index    int    `json:"index"`
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Operator string `json:"operator,omitempty"`
	Field    string `json:"field,omitempty"`
	Matched  int64  `json:"matched"`
}

// PlaylistRulePreview is the read-only result of evaluating a smart playlist rule. It never
// creates or updates a playlist or its tracks.
type PlaylistRulePreview struct {
	// Total is the number of visible tracks matching the whole rule, before the rule's own limit.
	Total int64 `json:"total"`
	// TopLevel is the conjunction of the rule's single top-level group: "all" or "any".
	TopLevel string `json:"topLevel"`
	// SampleSize is the number of tracks actually returned in Sample.
	SampleSize int `json:"sampleSize"`
	// Sample is a stable, finite sample ordered by the rule's sort (with the track id as tiebreaker).
	Sample MediaFiles `json:"sample"`
	// Conditions holds one hit count per top-level condition, in rule order.
	Conditions []PlaylistConditionStat `json:"conditions"`
	// QueryCount is how many SQL queries the preview executed (cost observability).
	QueryCount int `json:"queryCount"`
	// MaxConditions is the configured cap that was applied to Conditions.
	MaxConditions int `json:"maxConditions"`
}

// CriteriaLocationError marks a rule that cannot be evaluated and points at the offending part,
// using the same path notation as the rule JSON (e.g. "all[1].contains").
type CriteriaLocationError struct {
	Path  string
	Field string
	Err   error
}

func (e *CriteriaLocationError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("invalid smart playlist rule at %s: %v", e.Path, e.Err)
	}
	return fmt.Sprintf("invalid smart playlist rule: %v", e.Err)
}

func (e *CriteriaLocationError) Unwrap() error { return e.Err }

// ErrPlaylistPreviewTooComplex is the sentinel wrapped by PlaylistPreviewCostError when a rule
// asks for more condition evaluations than the configured query-cost cap allows.
var ErrPlaylistPreviewTooComplex = errors.New("smart playlist rule exceeds the configurable preview query cost limit")

// PlaylistPreviewCostError reports that evaluating every top-level condition would issue more
// count queries than the configured cap. No preview queries are executed after it is raised.
type PlaylistPreviewCostError struct {
	Limit          int
	ConditionCount int
}

func (e *PlaylistPreviewCostError) Error() string {
	return fmt.Sprintf("smart playlist rule has %d top-level conditions, above the preview cost limit of %d",
		e.ConditionCount, e.Limit)
}

// Is makes errors.Is(err, ErrPlaylistPreviewTooComplex) match a cost error.
func (e *PlaylistPreviewCostError) Is(target error) bool {
	return target == ErrPlaylistPreviewTooComplex
}
