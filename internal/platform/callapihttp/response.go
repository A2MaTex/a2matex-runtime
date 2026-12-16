package callapihttp

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// Result contains sensitive attempt-local data, never a persistence or SSE DTO.
type Result = callapi.Result

func readResponseJSON(ctx context.Context, body io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, constants.CallAPIMaxResponseJSONBytes+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > constants.CallAPIMaxResponseJSONBytes || !utf8.Valid(raw) {
		return nil, xerror.ErrCallAPIResponseInvalid
	}
	return raw, nil
}

func readPrefix(body io.Reader) (string, bool, error) {
	reader := bufio.NewReaderSize(body, constants.CallAPIResponseBufferBytes)
	var prefix strings.Builder
	prefix.Grow(constants.CallAPIMaxResponseTextBytes)
	for {
		r, _, err := reader.ReadRune()
		if errors.Is(err, io.EOF) {
			return prefix.String(), false, nil
		}
		if err != nil {
			return "", false, err
		}
		if prefix.Len()+utf8.RuneLen(r) > constants.CallAPIMaxResponseTextBytes {
			return prefix.String(), true, nil
		}
		prefix.WriteRune(r)
	}
}

func configuration(reason string) error {
	return &xerror.OperationError{Operation: "configure_http_transport", Detail: reason, Err: xerror.ErrCallAPIConfiguration}
}

// Only fixed messages and context identity cross this boundary. Never retain a
// raw URL/DNS/TLS/socket/body error in a logged chain.
func failure(operation, reason, code string, contextErr error) error {
	message := "HTTP request failed"
	switch code {
	case constants.CommandInputUnsupported:
		message = "HTTP request configuration is unsupported"
	case constants.HTTPDestinationBlocked:
		message = "HTTP destination is blocked or its TLS identity could not be verified"
	case constants.HTTPTransportFailed:
		message = "HTTP connection or transfer failed"
	case constants.HTTPOutcomeUnknown:
		message = "HTTP request outcome is unknown; the request was not retried"
	case constants.HTTPResponseUnsupported:
		message = "HTTP response protocol or encoding is unsupported"
	case constants.HTTPResponseExtractionFailed:
		message = constants.HTTPResponseExtractionFailedMessage
	}
	return &xerror.OperationError{Operation: operation, Detail: reason,
		Err: errors.Join(xerror.CommandError{Code: code, Message: message}, contextErr)}
}

func contextFailure(err error) error {
	return failure("execute_http_request", "context_ended", constants.HTTPTransportFailed, err)
}

// Retain context cancellation/deadline identity without a network error chain.
func currentContextError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return contextFailure(ctx.Err())
	}
	return err
}
