// Package setvariable evaluates scalar operations; the engine owns publication.
package setvariable

import (
	"context"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/flow"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// Prepare evaluates one owned candidate without assigning execution identity or writing.
func Prepare(ctx context.Context, config, inputs ir.Object) (execution.VariableWrite, error) {
	model, _, err := variableoperation.DecodeConfig(ctx, config)
	if err != nil {
		return execution.VariableWrite{}, xerror.WithOperation("prepare_variable_assignment", err)
	}
	if model == nil {
		return execution.VariableWrite{}, xerror.WithOperation("prepare_variable_assignment", xerror.CommandError{
			Code: constants.CommandInputUnsupported, Message: "Set Variable configuration is invalid",
		})
	}
	value, err := Evaluate(ctx, model, inputs)
	if err != nil {
		return execution.VariableWrite{}, xerror.WithOperation("prepare_variable_assignment", err)
	}
	return execution.VariableWrite{Name: model.Name, Scope: model.Scope, Value: value}, nil
}

func Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	if err := flow.CheckAttempt(ctx); err != nil {
		return nil, xerror.WithOperation("check_attempt", err)
	}
	write, err := Prepare(ctx, call.Config, call.Inputs)
	if err != nil {
		return nil, err
	}
	if err := flow.CheckAttempt(ctx); err != nil {
		return nil, xerror.WithOperation("check_attempt", err)
	}
	if call.StageVariable == nil {
		return nil, xerror.WithOperation("stage_variable_value", xerror.CommandError{
			Code: constants.InternalError, Message: "Set Variable staging contract is invalid",
		})
	}
	if err := call.StageVariable(ctx, write.Value); err != nil {
		return nil, xerror.WithOperation("stage_variable_value", err)
	}
	return map[string]any{}, nil
}
