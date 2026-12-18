package services

import (
	"context"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type ReportReadRepository interface {
	ReadReportPage(context.Context, execution.ReportQuery) (execution.StoredReportPage, error)
}

// ReportService reads saved results without consulting live execution authority.
type ReportService struct{ repository ReportReadRepository }

func NewReportService(repository ReportReadRepository) *ReportService {
	return &ReportService{repository: repository}
}

func (s *ReportService) Reports(ctx context.Context, query execution.ReportQuery) (execution.ReportPage, error) {
	if err := ctx.Err(); err != nil {
		return execution.ReportPage{}, xerror.WithOperation("read_execution_reports", err)
	}
	if !query.Valid() {
		return execution.ReportPage{}, xerror.ErrExecutionInvalidInput
	}
	if s == nil || s.repository == nil {
		return execution.ReportPage{}, xerror.WithOperation("configure_report_reader", xerror.ErrExecutionLifecycleInvalid)
	}
	stored, err := s.repository.ReadReportPage(ctx, query)
	if err != nil {
		return execution.ReportPage{}, xerror.WithOperation("read_execution_reports", err)
	}
	columns := make([]report.Column, 0)
	if stored.Schema != nil {
		columns, err = report.DecodeColumns(ctx, stored.Schema)
		if err != nil {
			return execution.ReportPage{}, reportPersistenceError("validate_stored_report_schema", err)
		}
	}
	page := execution.ReportPage{RunGroupID: query.RunGroupID, Status: stored.Status, Columns: columns,
		Devices: make([]execution.DeviceReportView, 0, len(stored.Devices)), NextAfterOrdinal: stored.NextAfterOrdinal}
	for _, row := range stored.Devices {
		if err := ctx.Err(); err != nil {
			return execution.ReportPage{}, xerror.WithOperation("read_execution_reports", err)
		}
		device := execution.DeviceReportView{DeviceExecutionID: row.ID, ADBSerial: row.ADBSerial, Status: row.Status}
		if saved := row.Report; saved != nil {
			stamp := time.UnixMilli(saved.UpdatedAt).UTC()
			updatedAt := stamp.Format(constants.ExecutionTimestampLayout)
			_, timeError := time.Parse(constants.ExecutionTimestampLayout, updatedAt)
			if stored.Schema == nil || saved.Sequence < 1 || saved.UpdatedAt < row.CreatedAt || len(saved.Values) > constants.ReportMaxBytes || timeError != nil {
				return execution.ReportPage{}, reportPersistenceError("validate_stored_report", xerror.ErrReportInvalid)
			}
			values, err := canonicalReportValues(ctx, columns, saved.Values)
			if err != nil {
				return execution.ReportPage{}, reportPersistenceError("validate_stored_report", err)
			}
			device.Report = &execution.ReportResult{Values: values, UpdatedAt: updatedAt}
		}
		page.Devices = append(page.Devices, device)
	}
	if err := ctx.Err(); err != nil {
		return execution.ReportPage{}, xerror.WithOperation("read_execution_reports", err)
	}
	return page, nil
}
