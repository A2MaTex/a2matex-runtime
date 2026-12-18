package reports

import "github.com/A2MaTex/a2matex-runtime/internal/execution"

type PageResponse = execution.ReportPage

type PageQuery struct {
	AfterOrdinal int64
	Limit        int
}
