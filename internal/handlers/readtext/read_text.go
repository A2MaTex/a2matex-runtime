package readtext

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Querier interface {
	QueryElement(context.Context, string, string) (adb.ElementQueryResult, error)
}

type ReadText struct{ querier Querier }

func NewReadText(querier Querier) *ReadText { return &ReadText{querier: querier} }

var selectorID = regexp.MustCompile(constants.AndroidSelectorIDPattern)

func (h *ReadText) Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("check_attempt", err)
	}
	if _, ok := ctx.Deadline(); !ok || !adb.ValidSerial(call.ADBSerial) {
		return nil, xerror.WithOperation("check_dispatch_context",
			xerror.CommandError{Code: constants.InternalError, Message: "invalid device query request"})
	}
	if len(call.Config) != 0 {
		return nil, inputError("unexpected_config_fields", "Read Text requires empty config")
	}
	raw, present := call.Inputs["selector_id"]
	if len(call.Inputs) != 1 || !present {
		return nil, inputError("unexpected_input_fields", "Read Text requires only the selector_id field")
	}
	var value *string
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return nil, inputError("invalid_selector_type", "Read Text requires selector_id to be a string")
	}
	if !selectorID.MatchString(*value) {
		return nil, inputError("invalid_selector_id", "Provide a full Android resource ID for Read Text")
	}
	result, err := h.querier.QueryElement(ctx, call.ADBSerial, *value)
	if err != nil {
		return nil, xerror.WithOperation("read_element_text", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("read_element_text", err)
	}
	if result.VisibleMatches == 0 {
		return nil, &xerror.OperationError{Operation: "read_element_text", Detail: "element_not_found",
			Err: xerror.CommandError{Code: constants.CommandFailed,
				Message: "No visible element matches this resource ID. Check the selector and ensure the element is present before reading."}}
	}
	if result.VisibleMatches != 1 {
		return nil, &xerror.OperationError{Operation: "read_element_text", Detail: "element_ambiguous",
			Err: xerror.CommandError{Code: constants.CommandFailed,
				Message: "More than one visible element matches this resource ID. Choose a resource ID that identifies one visible element."}}
	}
	return map[string]any{"text": result.Text}, nil
}

func inputError(reason, message string) error {
	return &xerror.OperationError{Operation: "validate_inputs", Detail: reason,
		Err: xerror.CommandError{Code: constants.CommandInputUnsupported, Message: message}}
}
