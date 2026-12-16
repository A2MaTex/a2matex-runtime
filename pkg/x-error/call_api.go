package xerror

import "errors"

var ErrCallAPIConfiguration = errors.New("Call API transport configuration is invalid")

var ErrCallAPIResponseInvalid = errors.New("Call API JSON response is invalid or exceeds its limit")
