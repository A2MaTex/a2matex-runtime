package adb

import (
	"context"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ElementQueryResult summarizes visible resource-ID matches in one fresh hierarchy.
type ElementQueryResult struct {
	// VisibleMatches saturates at 2, meaning more than one match.
	VisibleMatches int
	// Text is meaningful only for exactly one visible match; empty text is valid.
	Text string
}

// QueryElement captures and queries once, without reading display size or dispatching an action.
func (d *Dispatcher) QueryElement(ctx context.Context, serial, resourceID string) (ElementQueryResult, error) {
	const operation = "query_element"
	if err := ctx.Err(); err != nil {
		return ElementQueryResult{}, xerror.WithOperation(operation, err)
	}
	if _, err := checkDispatchContext(ctx, serial); err != nil {
		return ElementQueryResult{}, xerror.WithOperation(operation, err)
	}
	if resourceID == "" || !utf8.ValidString(resourceID) {
		return ElementQueryResult{}, xerror.WithOperation(operation, xerror.CommandError{
			Code: constants.CommandInputUnsupported, Message: "Provide a nonempty Android resource ID for the element query",
		})
	}
	data, err := d.readHierarchy(ctx, serial)
	if err != nil {
		return ElementQueryResult{}, xerror.WithOperation(operation, err)
	}
	match, err := parseHierarchy(ctx, data, resourceID)
	if err != nil {
		return ElementQueryResult{}, xerror.WithOperation(operation, err)
	}
	if err := ctx.Err(); err != nil {
		return ElementQueryResult{}, xerror.WithOperation(operation, err)
	}
	return ElementQueryResult{VisibleMatches: match.visibleMatches, Text: match.text}, nil
}
