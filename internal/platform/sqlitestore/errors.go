package sqlitestore

import (
	"errors"
	"strconv"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// IsBusy classifies primary and extended lock codes without retaining raw SQL
// driver messages in the public error chain.
func IsBusy(cause error) bool {
	const primaryCodeMask = 0xff
	var driverError *sqlite.Error
	if !errors.As(cause, &driverError) {
		return false
	}
	code := driverError.Code() & primaryCodeMask
	return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
}

// ErrorDetail reports an extended SQLite result code without rendering the driver error.
func ErrorDetail(cause error) string {
	var driverError *sqlite.Error
	if errors.As(cause, &driverError) {
		return "sqlite_code=" + strconv.Itoa(driverError.Code())
	}
	return ""
}

func storeFailure(operation, message string, cause error) error {
	detail := message
	if code := ErrorDetail(cause); code != "" {
		detail += " (" + code + ")"
	}
	return &xerror.OperationError{Operation: operation, Detail: detail, Err: errors.New(message)}
}
