package reports

import (
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func decodeRequest(id string, request *http.Request) (PageQuery, bool) {
	query := PageQuery{AfterOrdinal: -1, Limit: constants.ReportDefaultPageSize}
	if !execution.ValidID(id) || request.ContentLength > 0 {
		return query, false
	}
	values, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return query, false
	}
	for key, entries := range values {
		if (key != "afterOrdinal" && key != "limit") || len(entries) != 1 || entries[0] == "" {
			return query, false
		}
		for _, digit := range entries[0] {
			if digit < '0' || digit > '9' {
				return query, false
			}
		}
		value, err := strconv.ParseInt(entries[0], 10, 64)
		if err != nil {
			return query, false
		}
		if key == "afterOrdinal" {
			query.AfterOrdinal = value
		} else {
			if value < 1 || value > constants.MaxAttemptPageSize {
				return query, false
			}
			query.Limit = int(value)
		}
	}
	if request.Body != nil && request.Body != http.NoBody {
		var first [1]byte
		if _, err := io.ReadFull(request.Body, first[:]); err != io.EOF {
			return query, false
		}
	}
	return query, true
}
