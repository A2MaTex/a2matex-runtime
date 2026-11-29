package keyevent

import (
	"context"
	"encoding/json"

	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Dispatcher interface {
	Dispatch(context.Context, string, adb.DeviceCommand) error
}

type KeyEvents struct {
	dispatcher Dispatcher
}

func NewKeyEvents(dispatcher Dispatcher) *KeyEvents {
	return &KeyEvents{dispatcher: dispatcher}
}

// Invoke sends the single configured key; Android owns its effect on the focused app.
func (h *KeyEvents) Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	if err := checkContext(ctx, call); err != nil {
		return nil, err
	}
	if len(call.Inputs) != 0 {
		return nil, keyEventError("inputs_not_empty")
	}
	raw, present := call.Config["keyCode"]
	if !present {
		return nil, keyEventError("key_code_missing")
	}
	if len(call.Config) != 1 {
		return nil, keyEventError("unexpected_config")
	}
	var command adb.KeyEventCommand
	if err := json.Unmarshal(raw, &command.KeyCode); err != nil {
		return nil, keyEventError("key_code_invalid_type")
	}
	if !command.Valid() {
		return nil, keyEventError("key_code_unsupported")
	}
	return h.dispatch(ctx, call, command)
}

func keyEventError(reason string) error {
	return &xerror.OperationError{Operation: "validate_key_event", Detail: reason,
		Err: xerror.CommandError{Code: constants.CommandInputUnsupported, Message: "Select one supported key for Key Event and leave its inputs empty"}}
}

func (h *KeyEvents) PressBack(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	return h.press(ctx, call, adb.PressBackCommand{})
}

func (h *KeyEvents) PressHome(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	return h.press(ctx, call, adb.PressHomeCommand{})
}

func (h *KeyEvents) press(ctx context.Context, call registry.Invocation, command adb.DeviceCommand) (map[string]any, error) {
	if err := checkContext(ctx, call); err != nil {
		return nil, err
	}
	if len(call.Config) != 0 || len(call.Inputs) != 0 {
		return nil, xerror.WithOperation("validate_inputs",
			xerror.CommandError{Code: constants.CommandInputUnsupported, Message: "Android key events require empty config and inputs"})
	}
	return h.dispatch(ctx, call, command)
}

func checkContext(ctx context.Context, call registry.Invocation) error {
	if err := ctx.Err(); err != nil {
		return xerror.WithOperation("check_attempt", err)
	}
	if _, ok := ctx.Deadline(); !ok || !adb.ValidSerial(call.ADBSerial) {
		return xerror.WithOperation("check_dispatch_context",
			xerror.CommandError{Code: constants.InternalError, Message: "invalid device dispatch request"})
	}
	return nil
}

func (h *KeyEvents) dispatch(ctx context.Context, call registry.Invocation, command adb.DeviceCommand) (map[string]any, error) {
	if err := h.dispatcher.Dispatch(ctx, call.ADBSerial, command); err != nil {
		return nil, xerror.WithOperation("dispatch_command", err)
	}
	return map[string]any{}, nil
}
