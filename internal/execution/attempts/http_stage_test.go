package attempts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/routing"
	httphandler "github.com/A2MaTex/a2matex-runtime/internal/handlers/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/screenshot"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/callapihttp"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type httpTransportFunc func(context.Context, callapihttp.Request) (callapihttp.Result, error)

func (f httpTransportFunc) Do(ctx context.Context, r callapihttp.Request) (callapihttp.Result, error) {
	return f(ctx, r)
}

type uploadFunc func(context.Context, execution.ArtifactScope, []string) (execution.ArtifactUpload, error)

func (f uploadFunc) AcquireUpload(ctx context.Context, s execution.ArtifactScope, ids []string) (execution.ArtifactUpload, error) {
	return f(ctx, s, ids)
}

type uploadBatch struct {
	parts            []execution.UploadArtifact
	released, closed int
	beforeRelease    func()
	releaseErr       error
}

func (b *uploadBatch) Parts() []execution.UploadArtifact { return b.parts }
func (b *uploadBatch) PayloadBytes() int64               { return 3 }
func (b *uploadBatch) Close() error {
	b.closed++
	for _, p := range b.parts {
		_ = p.Reader.Close()
	}
	return nil
}
func (b *uploadBatch) ReleaseCommitted(context.Context) error {
	if b.beforeRelease != nil {
		b.beforeRelease()
	}
	b.released++
	return b.releaseErr
}

func TestHTTPArtifactCheckpointSettlement(t *testing.T) {
	const id = "b4c35cce-a51a-49a5-a2cb-4ad1f561b2ac"
	for _, name := range []string{"success", "keep", "non2xx", "read failure", "partial", "cancel", "finish rollback", "readback", "stale", "release failure", "foreign"} {
		t.Run(name, func(t *testing.T) {
			r := httpRequest()
			r.Node.Config["method"] = json.RawMessage(`"POST"`)
			retention := "RELEASE_AFTER_CONFIRM"
			if name == "keep" {
				retention = "KEEP"
			}
			r.Node.Config["body"] = json.RawMessage(`{"type":"MULTIPART","fields":[{"name":"evidence","inputKey":"file","type":"ARTIFACT"}],"artifactRetention":"` + retention + `"}`)
			r.Node.Config["responseFields"] = json.RawMessage(`[{"name":"token","pointer":"/data/token","type":"string","required":true}]`)
			r.Node.Inputs["file"] = json.RawMessage(`{"source":"LITERAL","value":"` + id + `"}`)
			if name == "non2xx" {
				r.Node.Config["responseMode"] = json.RawMessage(`"RETURN_STATUS"`)
			}
			repo, cp, _ := storeFixture(t, r)
			var checkpoints Checkpoints = cp
			if name == "readback" || name == "finish rollback" {
				checkpoints = services.NewCheckpointService(&uncertainRepository{ExecutionRepository: repo, at: 2, commit: name == "readback"}, nil)
			}
			if name == "stale" {
				checkpoints = duplicateFinish{cp}
			}
			if other, ok := checkpoints.(*services.CheckpointService); ok && other != cp {
				t.Cleanup(func() { _ = other.Shutdown(context.Background()) })
			}
			batch := &uploadBatch{parts: []execution.UploadArtifact{{ID: id, Filename: id + ".png", MediaType: "image/png", ByteLength: 3, Reader: io.NopCloser(strings.NewReader("png"))}}}
			batch.beforeRelease = func() {
				rows := storedAttempts(t, repo, r)
				if len(rows) != 1 || rows[0].Status != constants.ExecutionSucceeded {
					t.Fatal("release before durable success")
				}
			}
			if name == "release failure" {
				batch.releaseErr = errors.New("private path")
			}
			d := dependencies(t, r, httphandler.Invoke, checkpoints)
			acquisitions, sends := 0, 0
			d.Uploader = uploadFunc(func(_ context.Context, scope execution.ArtifactScope, ids []string) (execution.ArtifactUpload, error) {
				acquisitions++
				if scope.RunGroupID != r.Ref.RunGroupID || scope.DeviceExecutionID != r.Ref.DeviceExecutionID || len(ids) != 1 || ids[0] != id {
					t.Fatal(scope, ids)
				}
				if name == "foreign" {
					return nil, xerror.ErrArtifactUnavailable
				}
				return batch, nil
			})
			cancelled := false
			r.Control = func() Control { return Control{GroupCancellation: cancelled} }
			sensitive := []byte(`{"data":{"token":"private-response-token"}}`)
			d.HTTP = httpTransportFunc(func(ctx context.Context, request callapihttp.Request) (callapihttp.Result, error) {
				sends++
				if request.Origin != "https://api.example.com" || !request.ReadResponseJSON || acquisitions != 1 {
					t.Fatal("unsafe transport handoff")
				}
				if err := request.BeforeSend(ctx); err != nil {
					return callapihttp.Result{}, err
				}
				data, err := io.ReadAll(request.HTTP.Body)
				if err != nil || int64(len(data)) != request.HTTP.ContentLength {
					t.Fatal(err)
				}
				result := callapihttp.Result{StatusCode: 200, RemoteOutcome: constants.CallAPIRemoteResponseReceived, RequestComplete: true, ResponseText: "private-response-preview", ResponseJSON: sensitive}
				if name == "non2xx" {
					result.StatusCode = 404
				}
				if name == "cancel" {
					cancelled = true
				}
				if name == "read failure" || name == "partial" {
					result.ResponseJSON = nil
					if name == "partial" {
						result.RequestComplete = false
					}
					return result, errors.Join(xerror.CommandError{Code: constants.HTTPTransportFailed}, nil)
				}
				return result, nil
			})
			got, err := coordinator(t, d).Run(t.Context(), r)
			confirmed := name != "finish rollback" && name != "stale"
			if confirmed && (err != nil || !got.Finished) || !confirmed && err == nil {
				t.Fatal(got, err)
			}
			release := name == "success" || name == "readback" || name == "release failure"
			if batch.released != map[bool]int{true: 1, false: 0}[release] || batch.closed != map[bool]int{true: 0, false: 1}[name == "foreign"] {
				t.Fatal("settlement", batch.released, batch.closed)
			}
			if sends != map[bool]int{true: 0, false: 1}[name == "foreign"] {
				t.Fatal(sends)
			}
			if sends > 0 && name != "read failure" && name != "partial" && strings.Trim(string(sensitive), "\x00") != "" {
				t.Fatal("complete response survived checkpoint")
			}
			page, e := repo.ReplayEvents(t.Context(), 0, 100)
			if e != nil {
				t.Fatal(e)
			}
			wire, _ := json.Marshal(page)
			if strings.Contains(string(wire), "private-response") || strings.Contains(string(wire), "responseText") || strings.Contains(string(wire), "token") {
				t.Fatal("response leaked to events")
			}
			if release && !strings.Contains(string(got.Outcome.Output), "private-response-token") {
				t.Fatal("RAM output missing")
			}
		})
	}
}

func TestHTTPAuthorityAndCapabilityGuards(t *testing.T) {
	for _, name := range []string{"missing transport", "missing uploader", "denied after TLS", "group cancelled", "duplicate send", "missing send", "ignored acquire", "deadline", "remaining budget"} {
		t.Run(name, func(t *testing.T) {
			r := httpRequest()
			cp := &checkpointStub{}
			invoked, sends, hooks := 0, 0, 0
			run := registry.Handler(func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				invoked++
				if name == "duplicate send" {
					_, _ = call.SendHTTP(ctx, &http.Request{})
					_, _ = call.SendHTTP(ctx, &http.Request{})
					_ = call.ObserveHTTP(callapi.AttemptSummary{RemoteOutcome: constants.CallAPIRemoteResponseReceived})
					return httpOutput(), nil
				}
				if name == "missing send" {
					_ = call.ObserveHTTP(callapi.AttemptSummary{RemoteOutcome: constants.CallAPIRemoteNotSent})
					return httpOutput(), nil
				}
				if name == "ignored acquire" {
					_, _ = call.AcquireHTTPArtifacts(ctx, []string{"foreign"})
					_ = call.ObserveHTTP(callapi.AttemptSummary{RemoteOutcome: constants.CallAPIRemoteNotSent})
					return httpOutput(), nil
				}
				return httphandler.Invoke(ctx, call)
			})
			d := dependencies(t, r, run, cp)
			deny := errors.New("authority denied")
			r.BeforeInvoke = func(_ context.Context, remaining int64) error {
				hooks++
				if name == "remaining budget" && hooks == 2 && remaining > 50 {
					t.Fatal("original timeout was reserved again", remaining)
				}
				if remaining < 1 || remaining > r.Node.TimeoutMS {
					t.Fatal(remaining)
				}
				if hooks == 2 && name == "denied after TLS" {
					return deny
				}
				return nil
			}
			cancelled := false
			r.Control = func() Control { return Control{GroupCancellation: cancelled} }
			d.HTTP = httpTransportFunc(func(ctx context.Context, request callapihttp.Request) (callapihttp.Result, error) {
				if name == "group cancelled" {
					cancelled = true
				}
				if name == "deadline" {
					<-ctx.Done()
				}
				if name == "remaining budget" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
					defer cancel()
				}
				if request.BeforeSend != nil {
					if err := request.BeforeSend(ctx); err != nil {
						return callapihttp.Result{RemoteOutcome: constants.CallAPIRemoteNotSent}, err
					}
				}
				sends++
				return callapihttp.Result{StatusCode: 200, RemoteOutcome: constants.CallAPIRemoteResponseReceived, RequestComplete: true}, nil
			})
			if name == "missing transport" {
				d.HTTP = nil
			}
			if name == "missing uploader" {
				r.Node.Config["method"] = json.RawMessage(`"POST"`)
				r.Node.Config["body"] = json.RawMessage(`{"type":"MULTIPART","fields":[{"name":"x","inputKey":"file","type":"ARTIFACT"}],"artifactRetention":"KEEP"}`)
			}
			if name == "deadline" {
				r.Node.TimeoutMS = 1
			}
			got, err := coordinator(t, d).Run(t.Context(), r)
			switch name {
			case "missing transport", "missing uploader":
				if err == nil || cp.begins != 0 || invoked != 0 {
					t.Fatal(got, err)
				}
			case "denied after TLS":
				if !errors.Is(err, deny) || !got.Began || got.Finished || cp.finishes != 0 || sends != 0 {
					t.Fatal(got, err, sends)
				}
			case "group cancelled":
				if err != nil || got.Outcome.Status != constants.ExecutionCancelled || sends != 0 {
					t.Fatal(got, err, sends)
				}
			case "remaining budget":
				if err != nil || got.Outcome.Status != constants.ExecutionSucceeded || hooks != 2 || sends != 1 {
					t.Fatal(got, err, hooks, sends)
				}
			case "deadline":
				if err != nil || got.Outcome.Status != constants.ExecutionTimedOut || sends != 0 {
					t.Fatal(got, err, sends)
				}
			default:
				if err != nil || got.Outcome.Status != constants.ExecutionFailed || sends > 1 {
					t.Fatal(got, err, sends)
				}
			}
		})
	}
}

func TestHTTPResolvedFiveSources(t *testing.T) {
	r := httpRequest()
	r.Node.Config["method"] = json.RawMessage(`"POST"`)
	r.Node.Config["body"] = json.RawMessage(`{"type":"JSON","template":{"literal":"","workflow":"","previous":"","flow":0,"global":false},"slots":[{"pointer":"/literal","inputKey":"literal"},{"pointer":"/workflow","inputKey":"workflow"},{"pointer":"/previous","inputKey":"previous"},{"pointer":"/flow","inputKey":"flow"},{"pointer":"/global","inputKey":"global"}]}`)
	r.Node.Inputs["literal"] = json.RawMessage(`{"source":"LITERAL","value":"Tiếng Việt 📷"}`)
	r.Node.Inputs["workflow"] = json.RawMessage(`{"source":"WORKFLOW_INPUT","inputName":"name"}`)
	r.Node.Inputs["previous"] = json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"login","field":"accessToken"}`)
	r.Node.Inputs["flow"] = json.RawMessage(`{"source":"FLOW_VARIABLE","name":"count"}`)
	r.Node.Inputs["global"] = json.RawMessage(`{"source":"GLOBAL_VARIABLE","name":"flag"}`)
	r.Values.WorkflowInputs = ir.Object{"name": json.RawMessage(`"workflow-value"`)}
	r.Values.CommittedOutputs = map[string]ir.Object{"login": {"accessToken": json.RawMessage(`"private-token"`)}, r.Node.ID: {"responseText": json.RawMessage(`"old visit"`)}}
	r.Values.Variables = bindings.VariableView{RunGroupID: r.Ref.RunGroupID, DeviceExecutionID: r.Ref.DeviceExecutionID,
		Lookup: func(_ context.Context, scope constants.VariableScope, name string) (json.RawMessage, bool, error) {
			if scope == constants.VariableScopeFlow && name == "count" {
				return json.RawMessage(`0`), true, nil
			}
			if scope == constants.VariableScopeRunGroup && name == "flag" {
				return json.RawMessage(`false`), true, nil
			}
			return nil, false, nil
		}}
	cp := &checkpointStub{}
	d := dependencies(t, r, httphandler.Invoke, cp)
	sends := 0
	d.HTTP = httpTransportFunc(func(ctx context.Context, request callapihttp.Request) (callapihttp.Result, error) {
		sends++
		if _, old := r.Values.CommittedOutputs[r.Node.ID]; old {
			t.Fatal("old visit output not invalidated")
		}
		if err := request.BeforeSend(ctx); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(request.HTTP.Body)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if json.Unmarshal(data, &got) != nil || got["literal"] != "Tiếng Việt 📷" || got["workflow"] != "workflow-value" || got["previous"] != "private-token" || got["flow"] != float64(0) || got["global"] != false {
			t.Fatal("binding encoding mismatch")
		}
		return callapihttp.Result{StatusCode: 200, RemoteOutcome: constants.CallAPIRemoteResponseReceived, RequestComplete: true}, nil
	})
	got, err := coordinator(t, d).Run(t.Context(), r)
	if err != nil || got.Outcome.Status != constants.ExecutionSucceeded || sends != 1 {
		t.Fatal(got, err, sends)
	}
	if strings.Contains(string(cp.last.Output), "private-token") || strings.Contains(string(cp.last.Output), "responseText") {
		t.Fatal("durable output is not projected")
	}
}

func TestHTTPRealScreenshotUploadAndRelease(t *testing.T) {
	for _, release := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep", true: "release"}[release], func(t *testing.T) {
			shot := screenshotRequest()
			repo, _, db := storeFixture(t, shot)
			artifacts := services.NewArtifactService(db, repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := artifacts.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := artifacts.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			cp := services.NewCheckpointService(repo, artifacts)
			t.Cleanup(func() {
				if err := cp.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			frame, _ := screenshotPNG(t)
			shotDeps := dependencies(t, shot, screenshot.NewScreenshot(screenshotCapture(func(context.Context, string) ([]byte, error) { return frame, nil })).Invoke, cp)
			shotDeps.Artifacts = artifacts
			upload := httpRequest()
			upload.Ref.RunGroupID, upload.Ref.DeviceExecutionID = shot.Ref.RunGroupID, shot.Ref.DeviceExecutionID
			upload.Ref.NodeID, upload.Node.ID = "upload", "upload"
			upload.ExpectedDeviceStatus, upload.ExpectedSequence = constants.ExecutionRunning, 1
			upload.Node.Config["method"] = json.RawMessage(`"POST"`)
			policy := "KEEP"
			if release {
				policy = "RELEASE_AFTER_CONFIRM"
			}
			upload.Node.Config["body"] = json.RawMessage(`{"type":"MULTIPART","fields":[{"name":"evidence","inputKey":"file","type":"ARTIFACT"}],"artifactRetention":"` + policy + `"}`)
			routes, err := routing.New(t.Context(), ir.Document{Nodes: []ir.Node{shot.Node, upload.Node, {ID: "end", Type: constants.EndNodeType, ErrorPolicy: constants.ErrorPolicyStop}}, Edges: []ir.Edge{{SourceNodeID: shot.Node.ID, SourcePort: "success", TargetNodeID: upload.Node.ID}, {SourceNodeID: upload.Node.ID, SourcePort: "success", TargetNodeID: "end"}}})
			if err != nil {
				t.Fatal(err)
			}
			shotDeps.Routes = routes
			captured, err := coordinator(t, shotDeps).Run(t.Context(), shot)
			if err != nil || !captured.Finished {
				t.Fatal(captured, err)
			}
			var output ir.Object
			if json.Unmarshal(captured.Outcome.Output, &output) != nil {
				t.Fatal("screenshot output")
			}
			var id string
			if json.Unmarshal(output["artifactId"], &id) != nil {
				t.Fatal("artifact ID")
			}
			upload.Node.Inputs["file"] = json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"` + shot.Node.ID + `","field":"artifactId"}`)
			upload.Values.CommittedOutputs = map[string]ir.Object{shot.Node.ID: output}
			d := dependencies(t, upload, httphandler.Invoke, cp)
			d.Uploader = artifacts
			d.Routes = routes
			d.HTTP = httpTransportFunc(func(ctx context.Context, r callapihttp.Request) (callapihttp.Result, error) {
				if err := r.BeforeSend(ctx); err != nil {
					t.Fatal(err)
				}
				// Maintenance cannot evict the file pinned by the actual upload batch.
				if _, err := artifacts.MaintainArtifacts(ctx); err != nil {
					t.Fatal(err)
				}
				_, params, err := mime.ParseMediaType(r.HTTP.Header.Get("Content-Type"))
				if err != nil {
					t.Fatal(err)
				}
				part, err := multipart.NewReader(r.HTTP.Body, params["boundary"]).NextPart()
				if err != nil {
					t.Fatal(err)
				}
				received, err := io.ReadAll(part)
				if err != nil || !bytes.Equal(received, frame) {
					t.Fatal("screenshot payload mismatch", err)
				}
				if _, err := repo.ArtifactByID(ctx, id); err != nil {
					t.Fatal("released before finish", err)
				}
				return callapihttp.Result{StatusCode: 200, RemoteOutcome: constants.CallAPIRemoteResponseReceived, RequestComplete: true}, nil
			})
			result, err := coordinator(t, d).Run(t.Context(), upload)
			if err != nil || result.Outcome.Status != constants.ExecutionSucceeded {
				t.Fatal(result, err)
			}
			for more := true; more; {
				more, err = artifacts.MaintainArtifacts(t.Context())
				if err != nil {
					t.Fatal(err)
				}
			}
			_, reader, err := artifacts.Open(t.Context(), id)
			if reader != nil {
				_ = reader.Close()
			}
			if release && !errors.Is(err, xerror.ErrExecutionNotFound) || !release && err != nil {
				t.Fatal("retention policy mismatch", err)
			}
		})
	}
}
