package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/callapihttp"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// HTTPTransport is shared stateless infrastructure; each Do owns exactly one transfer.
type HTTPTransport interface {
	Do(context.Context, callapihttp.Request) (callapihttp.Result, error)
}

// httpStage owns transfer evidence and artifact pins until final checkpoint settlement.
// Its callbacks are synchronous, single-use capabilities for one handler call.
type httpStage struct {
	config                             *callapi.Config
	transport                          HTTPTransport
	uploader                           execution.ArtifactUploader
	request                            Request
	ids                                []string
	batch                              execution.ArtifactUpload
	result                             callapi.Result
	transferErr, failure, authorityErr error
	acquired, sent, closed             bool
}

func (c *Coordinator) httpStage(ctx context.Context, request Request) (*httpStage, error) {
	raw, err := json.Marshal(request.Node.Config)
	if err != nil {
		return nil, xerror.ErrInvocationInvalid
	}
	config, issues := callapi.Decode(ctx, raw)
	if len(issues) != 0 {
		return nil, xerror.ErrInvocationInvalid
	}
	required := false
	for _, field := range config.Body.Fields {
		required = required || field.Type == "ARTIFACT"
	}
	if c.dependencies.HTTP == nil || (required && c.dependencies.Uploader == nil) {
		return nil, attemptError("http_dependencies_unavailable", xerror.ErrInvocationInvalid)
	}
	return &httpStage{config: config, transport: c.dependencies.HTTP, uploader: c.dependencies.Uploader, request: request,
		result: callapi.Result{RemoteOutcome: constants.CallAPIRemoteNotSent}}, nil
}

func (s *httpStage) resolve(inputs map[string]json.RawMessage) {
	for _, row := range s.config.Body.Fields {
		if row.Type == "ARTIFACT" {
			var id string
			if json.Unmarshal(inputs[row.InputKey], &id) != nil {
				s.failure = xerror.ErrInvocationInvalid
				return
			}
			s.ids = append(s.ids, id)
		}
	}
}

func (s *httpStage) acquire(ctx context.Context, ids []string) (parts []callapi.UploadPart, err error) {
	defer func() {
		if err != nil {
			s.failure = err
		}
	}()
	if s.closed || s.acquired || s.sent || len(ids) == 0 || !slices.Equal(ids, s.ids) || s.uploader == nil {
		return nil, xerror.ErrInvocationInvalid
	}
	s.acquired = true
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.batch, err = s.uploader.AcquireUpload(ctx, execution.ArtifactScope{RunGroupID: s.request.Ref.RunGroupID,
		DeviceExecutionID: s.request.Ref.DeviceExecutionID}, ids)
	if err != nil {
		return nil, err
	}
	if s.batch == nil {
		return nil, xerror.ErrInvocationInvalid
	}
	return s.batch.Parts(), nil
}

func (s *httpStage) send(ctx context.Context, r *http.Request) (result callapi.Result, err error) {
	defer func() {
		if err != nil {
			s.failure = err
		}
	}()
	if s.closed || s.sent || s.failure != nil || (len(s.ids) > 0 && s.batch == nil) {
		return s.result, xerror.ErrInvocationInvalid
	}
	s.sent = true
	s.result, s.transferErr = s.transport.Do(ctx, callapihttp.Request{Origin: s.config.Origin, HTTP: r,
		BeforeSend: s.beforeSend, ReadResponseJSON: len(s.config.ResponseFields) > 0})
	return s.result, s.transferErr
}

func (s *httpStage) beforeSend(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if snapshot(s.request).GroupCancellation {
		return context.Canceled
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return xerror.ErrInvocationInvalid
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	timeout := (remaining + time.Millisecond - 1) / time.Millisecond
	if int64(timeout) > s.request.Node.TimeoutMS {
		timeout = time.Duration(s.request.Node.TimeoutMS)
	}
	if s.request.BeforeInvoke != nil {
		if err := s.request.BeforeInvoke(ctx, int64(timeout)); err != nil {
			s.authorityErr = err
			return err
		}
	}
	return ctx.Err()
}

func (s *httpStage) payload() int64 {
	if s.batch != nil {
		return s.batch.PayloadBytes()
	}
	return 0
}

func (s *httpStage) complete(observation invocation.Observation) error {
	s.closed = true
	// No complete response bytes survive into checkpoint work.
	clear(s.result.ResponseJSON)
	s.result.ResponseJSON = nil
	if s.failure != nil && observation.HandlerError == nil {
		return xerror.ErrInvocationInvalid
	}
	if observation.Output == nil || observation.HandlerError != nil || observation.AttemptError != nil || observation.ParentError != nil {
		return nil
	}
	expected := s.result.Summary(s.payload(), s.transferErr == nil)
	if !s.sent || s.transferErr != nil || !expected.Successful() || observation.HTTPSummary == nil || !expected.Equal(*observation.HTTPSummary) {
		return xerror.ErrInvocationInvalid
	}
	return nil
}

func (s *httpStage) authorityFailure() error {
	if s.authorityErr != nil && !errors.Is(s.authorityErr, context.Canceled) && !errors.Is(s.authorityErr, context.DeadlineExceeded) {
		return s.authorityErr
	}
	return nil
}

func (s *httpStage) cleanup(owner context.Context, confirmedSuccess bool) {
	s.closed = true
	clear(s.result.ResponseJSON)
	s.result.ResponseJSON = nil
	if s.batch == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(owner), constants.CheckpointTimeout)
	defer cancel()
	if deadline := snapshot(s.request).ShutdownDeadline; !deadline.IsZero() {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, deadline)
		defer stop()
	}
	if confirmedSuccess && s.config.Body.ArtifactRetention == "RELEASE_AFTER_CONFIRM" && s.sent && s.transferErr == nil &&
		s.result.RemoteOutcome == constants.CallAPIRemoteResponseReceived && s.result.RequestComplete && s.result.StatusCode >= 200 && s.result.StatusCode < 300 {
		if err := s.batch.ReleaseCommitted(ctx); err != nil {
			s.cleanupLog(ctx, "release_http_artifacts")
		}
	}
	if err := s.batch.Close(); err != nil {
		s.cleanupLog(ctx, "close_http_artifacts")
	}
}
func (s *httpStage) cleanupLog(ctx context.Context, operation string) {
	// A cleanup error must not retry an already committed remote action or leak file paths.
	slog.ErrorContext(ctx, "HTTP artifact cleanup failed", "component", "node_attempt", "event", "http_artifact_cleanup_failed",
		"operation", operation, "run_group_id", s.request.Ref.RunGroupID, "device_execution_id", s.request.Ref.DeviceExecutionID,
		"attempt_id", s.request.Ref.AttemptID)
}
