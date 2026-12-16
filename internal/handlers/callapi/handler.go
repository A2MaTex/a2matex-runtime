// Package callapi executes one HTTP request using attempt-owned IO capabilities.
package callapi

import (
	"context"
	"encoding/json"
	"errors"

	contract "github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func Invoke(ctx context.Context, call registry.Invocation) (output map[string]any, err error) {
	summary := contract.AttemptSummary{RemoteOutcome: constants.CallAPIRemoteNotSent}
	if call.ObserveHTTP == nil {
		return nil, xerror.ErrInvocationInvalid
	}
	defer func() {
		if observeErr := call.ObserveHTTP(summary); observeErr != nil {
			output, err = nil, observeErr
		}
	}()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok || call.SendHTTP == nil {
		return nil, xerror.ErrInvocationInvalid
	}
	raw, encodeErr := json.Marshal(call.Config)
	if encodeErr != nil {
		return nil, failure(constants.CommandInputUnsupported)
	}
	config, issues := contract.Decode(ctx, raw)
	if len(issues) != 0 {
		return nil, failure(constants.CommandInputUnsupported)
	}
	values, err := config.ResolvedValues(ctx, call.Inputs)
	if err != nil {
		return nil, err
	}
	request, err := config.Request(ctx, values)
	if err != nil {
		return nil, err
	}
	payload, err := prepareBody(ctx, request, config, values, call.AcquireHTTPArtifacts)
	if err != nil {
		return nil, adaptError(err)
	}
	if request.Body != nil {
		defer request.Body.Close()
	}
	result, sendErr := call.SendHTTP(ctx, request)
	summary = result.Summary(payload, sendErr == nil)
	if sendErr != nil {
		return nil, adaptError(sendErr)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !summary.Successful() {
		return nil, xerror.ErrInvocationInvalid
	}
	if config.ResponseMode == "REQUIRE_2XX" && !*summary.HTTPOk {
		return nil, failure(constants.HTTPStatusRejected)
	}
	extracted, err := config.ExtractResponse(ctx, result.ResponseJSON)
	if err != nil {
		return nil, err
	}
	output = map[string]any{"statusCode": result.StatusCode, "httpOk": *summary.HTTPOk,
		"responseText": result.ResponseText, "responseTruncated": result.ResponseTruncated, "uploadedBytes": payload}
	for key, raw := range extracted {
		var value any
		if json.Unmarshal(raw, &value) != nil {
			return nil, xerror.ErrInvocationInvalid
		}
		output[key] = value
	}
	return output, nil
}

// Drop multi-cause transport chains and dynamic messages at the handler boundary.
// Context evidence is independently retained by the invoker.
func adaptError(err error) error {
	for _, sentinel := range []error{xerror.ErrExecutionPersistence, xerror.ErrExecutionCommitUnknown, xerror.ErrCheckpointFatal, xerror.ErrCheckpointStopped, xerror.ErrRecoveryIntegrity} {
		if errors.Is(err, sentinel) {
			return xerror.WithOperation("execute_http_request", sentinel)
		}
	}
	if errors.Is(err, xerror.ErrArtifactUnavailable) {
		return failure(constants.ArtifactUnavailable)
	}
	if errors.Is(err, xerror.ErrExecutionInvalidInput) {
		return failure(constants.CommandInputUnsupported)
	}
	var command xerror.CommandError
	var pointer *xerror.CommandError
	known := errors.As(err, &command)
	if !known && errors.As(err, &pointer) && pointer != nil {
		command, known = *pointer, true
	}
	if known {
		switch command.Code {
		case constants.CommandInputUnsupported, constants.HTTPDestinationBlocked, constants.HTTPTransportFailed,
			constants.HTTPOutcomeUnknown, constants.HTTPResponseUnsupported, constants.HTTPResponseExtractionFailed:
			return failure(command.Code)
		}
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return xerror.WithOperation("execute_http_request", xerror.ErrInvocationInvalid)
}

func failure(code string) error {
	message := constants.HTTPInputUnsupportedMessage
	switch code {
	case constants.ArtifactUnavailable:
		message = constants.HTTPArtifactUnavailableMessage
	case constants.HTTPDestinationBlocked:
		message = constants.HTTPDestinationBlockedMessage
	case constants.HTTPTransportFailed:
		message = constants.HTTPTransportFailedMessage
	case constants.HTTPOutcomeUnknown:
		message = constants.HTTPOutcomeUnknownMessage
	case constants.HTTPResponseUnsupported:
		message = constants.HTTPResponseUnsupportedMessage
	case constants.HTTPResponseExtractionFailed:
		message = constants.HTTPResponseExtractionFailedMessage
	case constants.HTTPStatusRejected:
		message = constants.HTTPStatusRejectedMessage
	}
	return xerror.WithOperation("execute_http_request", xerror.CommandError{Code: code, Message: message})
}
