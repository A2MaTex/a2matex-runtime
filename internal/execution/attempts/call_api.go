package attempts

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// prepareHTTP retains safe evidence even when normalization later selects Cancel or timeout.
func prepareHTTP(ctx context.Context, observation *invocation.Observation, checked json.RawMessage, stageError error, config ir.Object) (json.RawMessage, error) {
	if observation.HTTPSummary == nil {
		// Invoker always supplies evidence once a Call API handler starts.
		observation.HTTPSummary = &execution.HTTPAttemptSummary{RemoteOutcome: constants.CallAPIRemoteNotSent}
	}
	if !observation.HTTPSummary.Valid() {
		return nil, xerror.ErrInvocationInvalid
	}
	if stageError != nil || observation.HandlerError != nil || observation.AttemptError != nil || observation.ParentError != nil {
		return nil, stageError
	}
	text, ok := observation.Output["responseText"].(string)
	projected, valid := execution.HTTPNodeOutputSummary(ctx, checked, config)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !ok || !utf8.ValidString(text) || !valid || !projected.Equal(*observation.HTTPSummary) {
		return nil, xerror.ErrInvocationInvalid
	}
	encoded, err := json.Marshal(projected)
	return encoded, err
}
