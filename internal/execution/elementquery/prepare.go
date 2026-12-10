package elementquery

import (
	"context"
	"encoding/json"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func NewMatcher(ctx context.Context, operation string, inputs map[string]json.RawMessage) (*Matcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("prepare_find_element", err)
	}
	if operation != constants.ElementOperatorEqual && operation != constants.ElementOperatorContains {
		return nil, invalidSelection()
	}
	containerID, containerOK := ir.DecodeScalarString(inputs["containerResourceId"])
	keyword, keywordOK := ir.DecodeScalarString(inputs["keyword"])
	if len(inputs) != 2 || !containerOK || !keywordOK || containerID == "" || keyword == "" {
		return nil, invalidOperand()
	}
	return &Matcher{operation: operation, containerID: containerID, keyword: keyword}, nil
}

// ValidFindInput applies the same nonempty Unicode contract at admission and resolution.
func ValidFindInput(raw json.RawMessage) bool {
	value, valid := ir.DecodeScalarString(raw)
	return valid && value != ""
}

func invalidSelection() error {
	return queryError("prepare_find_element", "selection_invalid", constants.CommandInputUnsupported, "Android element search does not match its contract")
}
func invalidOperand() error {
	return queryError("prepare_find_element", "input_invalid", constants.CommandInputUnsupported, "Find Element needs a nonempty container resource ID and keyword")
}
func queryError(operation, reason, code, message string) error {
	return &xerror.OperationError{Operation: operation, Detail: reason, Err: xerror.CommandError{Code: code, Message: message}}
}
