package attempts

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// prepareHTTP retains safe evidence even when normalization later selects Cancel or timeout.
func prepareHTTP(observation *invocation.Observation, checked json.RawMessage, stageError error) (json.RawMessage, error) {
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
	projected, valid := execution.HTTPOutputSummary(checked)
	if !ok || !utf8.ValidString(text) || !valid || !projected.Equal(*observation.HTTPSummary) {
		return nil, xerror.ErrInvocationInvalid
	}
	encoded, err := json.Marshal(projected)
	return encoded, err
}
