package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func validReportFinish(request execution.FinishAttemptRequest) bool {
	if request.NodeType != constants.SaveReportNodeType || request.Status != constants.ExecutionSucceeded {
		return request.Report == nil
	}
	var output ir.Object
	return request.Report != nil && request.Retry == nil && !request.GroupCancellation &&
		request.Artifact == nil && request.DiscardArtifactID == "" && request.HTTPSummary == nil && len(request.Error) == 0 &&
		json.Unmarshal(request.Output, &output) == nil && output != nil && len(output) == 0
}

// prepareDeviceReport runs only for a new successful Save Report under the writer gate.
func prepareDeviceReport(ctx context.Context, tx execution.CheckpointTx, request execution.FinishAttemptRequest, checkpoint execution.CheckpointState) (*execution.ReportState, error) {
	if request.Report == nil {
		return nil, nil
	}
	stored, err := tx.ReportState(ctx, request.AttemptRef)
	if err != nil {
		return nil, err
	}
	columns, err := report.DecodeColumns(ctx, stored.Schema)
	if err != nil {
		return nil, reportPersistenceError("decode_report_schema", err)
	}
	if previous := stored.Report; previous != nil {
		if previous.Sequence < 1 || previous.Sequence >= checkpoint.Attempt.Sequence || previous.UpdatedAt < checkpoint.DeviceCreatedAt {
			return nil, reportPersistenceError("check_previous_report", xerror.ErrReportInvalid)
		}
		if _, err := canonicalReportValues(ctx, columns, previous.Values); err != nil {
			return nil, reportPersistenceError("validate_previous_report", err)
		}
		if previous.UpdatedAt > request.Now.UnixMilli() {
			return nil, xerror.ErrExecutionInvalidInput
		}
	}
	values, err := canonicalReportValues(ctx, columns, request.Report.Values)
	if err != nil {
		return nil, reportPersistenceError("validate_staged_report", err)
	}
	return &execution.ReportState{Schema: bytes.Clone(stored.Schema), Report: &execution.DeviceReport{
		Values: values, Sequence: checkpoint.Attempt.Sequence, UpdatedAt: request.Now.UnixMilli(),
	}}, nil
}

func canonicalReportValues(ctx context.Context, columns []report.Column, raw json.RawMessage) (json.RawMessage, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, xerror.ErrReportInvalid
	}
	// Check raw keys too: encoding/json otherwise replaces an escaped lone surrogate.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := i
		for i++; i < len(raw); i++ {
			if raw[i] == '\\' {
				i++
				continue
			}
			if raw[i] == '"' {
				break
			}
		}
		if _, valid := ir.DecodeScalarString(raw[start : i+1]); !valid {
			return nil, xerror.ErrReportInvalid
		}
	}
	var values ir.Object
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return nil, xerror.ErrReportInvalid
	}
	return report.EncodeValues(ctx, columns, values)
}

func reportPersistenceError(operation string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return xerror.WithOperation(operation, err)
	}
	return xerror.WithOperation(operation, xerror.ErrExecutionPersistence)
}

func matchesReport(expected, stored *execution.ReportState) bool {
	return expected == nil || (stored != nil && stored.Report != nil &&
		bytes.Equal(expected.Schema, stored.Schema) && expected.Report.Sequence == stored.Report.Sequence &&
		expected.Report.UpdatedAt == stored.Report.UpdatedAt && bytes.Equal(expected.Report.Values, stored.Report.Values))
}
