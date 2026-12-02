package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/consts"
	. "github.com/navidrome/navidrome/db/sqlb"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/criteria"
)

// PreviewRules evaluates a rule with the formal refresh's parsing, joins and permission filtering,
// running only SELECTs; it never refreshes or persists playlists referenced by inPlaylist rules.
func (r *playlistRepository) PreviewRules(ctx context.Context, rules *criteria.Criteria, options model.PlaylistPreviewOptions) (*model.PlaylistRulePreview, error) {
	if rules == nil || rules.Expression == nil {
		return nil, &model.CriteriaLocationError{Path: "rules", Err: errors.New("missing rules (key 'all' or 'any')")}
	}
	usr := loggedUser(ctx)
	cSQL := newSmartPlaylistCriteria(*rules, withSmartPlaylistOwner(*usr))

	sampleSize := options.SampleSize
	if sampleSize <= 0 {
		sampleSize = consts.DefaultSmartPlaylistPreviewSampleSize
	}
	if sampleSize > consts.MaxSmartPlaylistPreviewSampleSize {
		sampleSize = consts.MaxSmartPlaylistPreviewSampleSize
	}
	maxConditions := options.MaxConditions
	if maxConditions <= 0 {
		maxConditions = conf.Server().SmartPlaylistPreviewMaxConditions
	}
	if maxConditions <= 0 {
		maxConditions = consts.DefaultSmartPlaylistPreviewMaxConditions
	}

	topKind, children := topLevelRule(rules.Expression)
	if len(children) > maxConditions {
		return nil, &model.PlaylistPreviewCostError{Limit: maxConditions, ConditionCount: len(children)}
	}

	// Build every leaf condition first, with its JSON path, so an invalid rule fails before any
	// query runs and the caller can locate the offending field/operator.
	for i, child := range children {
		if err := validatePreviewExpr(cSQL, child, fmt.Sprintf("%s[%d]", topKind, i)); err != nil {
			return nil, err
		}
	}
	wholeCond, err := cSQL.where()
	if err != nil {
		return nil, &model.CriteriaLocationError{Path: topKind, Err: err}
	}

	preview := &model.PlaylistRulePreview{
		TopLevel:      topKind,
		SampleSize:    sampleSize,
		MaxConditions: maxConditions,
		Conditions:    make([]model.PlaylistConditionStat, 0, len(children)),
	}
	queryCount := 0

	// Total hit count over the whole rule, mirroring resolvePercentageLimit's count query.
	totalSq := Select("count(*) as count").From("media_file")
	totalSq = cSQL.applyExpressionJoins(totalSq, usr.ID)
	totalSq = r.applyLibraryFilter(ctx, totalSq, "media_file")
	totalSq = totalSq.Where(wholeCond)
	total, err := r.queryValue[int64](ctx, totalSq)
	if err != nil {
		return nil, fmt.Errorf("error counting smart playlist preview matches: %w", err)
	}
	preview.Total = total
	queryCount++

	// One independent count per top-level condition, each with only the joins its fields need.
	for i, child := range children {
		cond, err := cSQL.exprSQL(child)
		if err != nil {
			return nil, &model.CriteriaLocationError{Path: fmt.Sprintf("%s[%d]", topKind, i), Err: err}
		}
		statSq := Select("count(*) as count").From("media_file")
		statSq = cSQL.applyJoins(statSq, previewJoinType(child), usr.ID)
		statSq = r.applyLibraryFilter(ctx, statSq, "media_file")
		statSq = statSq.Where(cond)
		matched, err := r.queryValue[int64](ctx, statSq)
		if err != nil {
			return nil, fmt.Errorf("error counting top-level condition %d: %w", i, err)
		}
		queryCount++

		kind, operator, field := describeCondition(child)
		preview.Conditions = append(preview.Conditions, model.PlaylistConditionStat{
			Index:    i,
			Path:     fmt.Sprintf("%s[%d]", topKind, i),
			Kind:     kind,
			Operator: operator,
			Field:    field,
			Matched:  matched,
		})
	}

	// Stable sample: the rule's own ordering plus the unique track id as a final tiebreaker so
	// equal sort keys never make the sample jump between requests.
	sampleSq := Select("media_file.*", "library.path as library_path", "library.name as library_name").
		From("media_file").
		LeftJoin("library on media_file.library_id = library.id")
	sampleSq = cSQL.applyRequiredJoins(sampleSq, usr.ID)
	sampleSq = r.applyLibraryFilter(ctx, sampleSq, "media_file")
	sampleSq = sampleSq.Where(wholeCond)
	sampleSq = sampleSq.OrderBy(cSQL.orderBy(), SQL("media_file.id asc")).Limit(uint64(sampleSize))
	rows, err := r.queryAll[dbMediaFiles](ctx, sampleSq)
	if err != nil {
		return nil, fmt.Errorf("error fetching smart playlist preview sample: %w", err)
	}
	preview.Sample = rows.toModels()
	preview.SampleSize = len(preview.Sample)
	queryCount++
	preview.QueryCount = queryCount

	return preview, nil
}

// topLevelRule normalizes the Criteria's single top-level group into its conjunction name and
// children. A bare leaf (accepted by the in-memory model and wrapped by Criteria.MarshalJSON) is
// treated as the only condition of an implicit "all" group.
func topLevelRule(expr criteria.Expression) (string, []criteria.Expression) {
	switch e := expr.(type) {
	case criteria.All:
		return "all", []criteria.Expression(e)
	case criteria.Any:
		return "any", []criteria.Expression(e)
	default:
		return "all", []criteria.Expression{expr}
	}
}

// validatePreviewExpr builds the SQL for every leaf at its JSON path. Groups are descended into so
// an invalid field inside a nested group is reported with the full path (e.g. all[0].any[1]).
func validatePreviewExpr(cSQL smartPlaylistCriteria, expr criteria.Expression, path string) error {
	switch e := expr.(type) {
	case criteria.All:
		for i, child := range e {
			childPath := fmt.Sprintf("%s.all[%d]", path, i)
			if err := validatePreviewExpr(cSQL, child, childPath); err != nil {
				return err
			}
		}
		return nil
	case criteria.Any:
		for i, child := range e {
			childPath := fmt.Sprintf("%s.any[%d]", path, i)
			if err := validatePreviewExpr(cSQL, child, childPath); err != nil {
				return err
			}
		}
		return nil
	default:
		if _, err := cSQL.exprSQL(expr); err != nil {
			return &model.CriteriaLocationError{Path: path, Field: criteriaFieldFromError(err), Err: err}
		}
		return nil
	}
}

// previewJoinType collects the joins one top-level condition's fields require.
func previewJoinType(expr criteria.Expression) smartPlaylistJoinType {
	var joins smartPlaylistJoinType
	_ = criteria.Walk(expr, func(e criteria.Expression) error {
		for field := range criteria.Fields(e) {
			joins |= fieldJoinType(field)
		}
		return nil
	})
	return joins
}

// describeCondition reports the structural kind, JSON operator and primary field of a top-level
// condition for display and tests.
func describeCondition(expr criteria.Expression) (kind, operator, field string) {
	switch expr.(type) {
	case criteria.All:
		return "group", "all", ""
	case criteria.Any:
		return "group", "any", ""
	}
	kind = "rule"
	operator = criteriaOperatorName(expr)
	for f := range criteria.Fields(expr) {
		field = f
		break
	}
	return kind, operator, field
}

func criteriaOperatorName(expr criteria.Expression) string {
	switch expr.(type) {
	case criteria.Is:
		return "is"
	case criteria.IsNot:
		return "isNot"
	case criteria.Gt:
		return "gt"
	case criteria.Lt:
		return "lt"
	case criteria.Before:
		return "before"
	case criteria.After:
		return "after"
	case criteria.Contains:
		return "contains"
	case criteria.NotContains:
		return "notContains"
	case criteria.StartsWith:
		return "startsWith"
	case criteria.EndsWith:
		return "endsWith"
	case criteria.InTheRange:
		return "inTheRange"
	case criteria.InTheLast:
		return "inTheLast"
	case criteria.NotInTheLast:
		return "notInTheLast"
	case criteria.InPlaylist:
		return "inPlaylist"
	case criteria.NotInPlaylist:
		return "notInPlaylist"
	case criteria.IsMissing:
		return "isMissing"
	case criteria.IsPresent:
		return "isPresent"
	default:
		return ""
	}
}

// criteriaFieldFromError extracts the field name already named in a criteria SQL error so the
// structured location error can carry it separately from the human-readable message.
func criteriaFieldFromError(err error) string {
	msg := err.Error()
	if _, after, ok := strings.CutLast(msg, ": "); ok {
		field := strings.TrimSpace(after)
		if field != "" && !strings.ContainsAny(field, " \t") {
			return field
		}
	}
	return ""
}
