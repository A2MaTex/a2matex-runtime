package xerror

import "errors"

var (
	ErrVariableInvalid     = errors.New("scoped variable request or checkpoint confirmation is invalid")
	ErrVariableUnavailable = errors.New("scoped variable store is closed or fenced")
	// ErrVariableNotPrepared releases the store gate before failed-attempt settlement.
	ErrVariableNotPrepared = errors.New("variable attempt did not succeed")
)
