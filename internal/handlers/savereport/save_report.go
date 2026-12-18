// Package savereport prepares selected values; the checkpoint owns persistence.
package savereport

import (
	"context"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/flow"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	if err := flow.CheckAttempt(ctx); err != nil {
		return nil, xerror.WithOperation("prepare_report_values", err)
	}
	if call.StageReport == nil {
		return nil, xerror.WithOperation("stage_report_values", xerror.CommandError{
			Code: constants.InternalError, Message: "Save Report staging is unavailable",
		})
	}
	config, issues, err := report.DecodeConfig(ctx, call.Config)
	if err != nil {
		return nil, xerror.WithOperation("prepare_report_values", err)
	}
	invalid := func() (map[string]any, error) {
		return nil, xerror.WithOperation("prepare_report_values", xerror.CommandError{
			Code:    constants.CommandInputUnsupported,
			Message: "Save Report requires a value of the configured type for every field",
		})
	}
	if len(issues) != 0 || config == nil || len(call.Inputs) != len(config.Fields) {
		return invalid()
	}
	values := make(ir.Object, len(config.Fields))
	for _, field := range config.Fields {
		value := call.Inputs[field.InputKey]
		if !report.ValidValue(value, field.Type) {
			return invalid()
		}
		values[field.Name] = value
	}
	encoded, err := report.EncodeValues(ctx, config.Columns(), values)
	if checkErr := flow.CheckAttempt(ctx); checkErr != nil {
		return nil, xerror.WithOperation("prepare_report_values", checkErr)
	}
	if err != nil {
		return nil, xerror.WithOperation("prepare_report_values", xerror.CommandError{
			Code: constants.CommandInputUnsupported, Message: "Report exceeds the size limit",
		})
	}
	if err := call.StageReport(ctx, encoded); err != nil {
		return nil, xerror.WithOperation("stage_report_values", err)
	}
	if err := flow.CheckAttempt(ctx); err != nil {
		return nil, xerror.WithOperation("stage_report_values", err)
	}
	return map[string]any{}, nil
}
