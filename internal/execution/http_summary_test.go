package execution

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
)

func TestHTTPSummaryProjectionAndClosedShape(t *testing.T) {
	full := `{"statusCode":200,"httpOk":true,"responseText":"private token 👋","responseTruncated":false,"uploadedBytes":0}`
	summary, ok := HTTPOutputSummary(json.RawMessage(full))
	if !ok || !summary.Successful() {
		t.Fatal(summary, ok)
	}
	encoded, _ := json.Marshal(summary)
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "responseText") {
		t.Fatal("response text escaped projection", string(encoded))
	}
	clone := summary.Clone()
	*clone.StatusCode = 404
	if *summary.StatusCode != 200 {
		t.Fatal("summary aliases its clone")
	}
	for _, raw := range []string{
		`{}`, `null`, `{"remoteOutcome":"UNKNOWN","remoteOutcome":"NOT_SENT"}`,
		`{"remoteOutcome":"UNKNOWN","url":"private"}`, `{"remoteOutcome":"UNKNOWN","uploadedBytes":null}`,
		`{"remoteOutcome":"UNKNOWN","statusCode":200,"httpOk":true}`,
		`{"remoteOutcome":"NOT_SENT","uploadedBytes":0}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED","statusCode":200,"httpOk":false}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED","statusCode":101,"httpOk":false}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED","responseTruncated":false}`,
		`{"remoteOutcome":"UNKNOWN","uploadedBytes":67108865}`,
		`{"remoteOutcome":"UNKNOWN","uploadedBytes":9223372036854775808}`,
		`{"remoteOutcome":"UNKNOWN","uploadedBytes":0.5}`,
	} {
		if _, ok := DecodeHTTPSummary(json.RawMessage(raw)); ok {
			t.Errorf("accepted invalid summary %s", raw)
		}
	}
	for _, raw := range []string{
		`{"remoteOutcome":"NOT_SENT"}`, `{"remoteOutcome":"UNKNOWN","uploadedBytes":0}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED"}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED","statusCode":200,"httpOk":true}`,
		`{"remoteOutcome":"RESPONSE_RECEIVED","statusCode":599,"httpOk":false,"responseTruncated":true,"uploadedBytes":67108864}`,
		string(encoded),
	} {
		if _, ok := DecodeHTTPSummary(json.RawMessage(raw)); !ok {
			t.Errorf("rejected safe evidence %s", raw)
		}
	}
	for _, raw := range []string{
		strings.Replace(full, `true`, `false`, 1),
		strings.Replace(full, `"private token 👋"`, `null`, 1),
		strings.Replace(full, `private token 👋`, `\ud800`, 1),
		strings.Replace(full, `private token 👋`, strings.Repeat("é", 1025), 1),
		strings.Replace(full, `"statusCode":200`, `"statusCode":200,"statusCode":200`, 1),
		strings.Replace(full, `"uploadedBytes":0`, `"uploadedBytes":0,"secret":"value"`, 1),
	} {
		if _, ok := HTTPOutputSummary(json.RawMessage(raw)); ok {
			t.Error("accepted invalid full output")
		}
	}
	boundary := strings.Replace(full, "private token 👋", strings.Repeat("é", 1024), 1)
	if _, ok := HTTPOutputSummary(json.RawMessage(boundary)); !ok {
		t.Fatal("rejected exact UTF-8 byte boundary")
	}
	negative := json.RawMessage(`{"statusCode":404,"httpOk":false,"responseText":"","responseTruncated":false,"uploadedBytes":0}`)
	if summary, ok := HTTPOutputSummary(negative); !ok || *summary.HTTPOk || *summary.UploadedBytes != 0 || *summary.ResponseTruncated {
		t.Fatal("false, empty or zero output lost", summary, ok)
	}
}

func TestHTTPTerminalEventEvidence(t *testing.T) {
	event := PendingEvent{Type: constants.EventAttemptStateChanged, RunGroupID: uuid.NewString(),
		DeviceExecutionID: uuid.NewString(), NodeAttemptID: uuid.NewString(), NodeID: "http", OccurredAt: time.Now()}
	for _, status := range []string{"FAILED", "TIMED_OUT", "CANCELLED", "INTERRUPTED", "RUNNING", "SUCCEEDED"} {
		fields := map[string]any{"status": status, "attemptNumber": 1, "httpSummary": map[string]any{"remoteOutcome": "UNKNOWN"}}
		if status != "CANCELLED" && status != "RUNNING" && status != "SUCCEEDED" {
			fields["error"] = map[string]any{"code": constants.HTTPTransportFailed, "message": HTTPErrorMessage(constants.HTTPTransportFailed), "retryable": false}
		}
		if status == "SUCCEEDED" {
			fields["output"] = map[string]any{}
		}
		event.Payload, _ = json.Marshal(fields)
		want := status != "RUNNING" && status != "SUCCEEDED"
		if ValidEvent(event) != want {
			t.Fatal("incorrect event shape", status, string(event.Payload))
		}
	}
	if validEventError(json.RawMessage(`{"code":"HTTP_TRANSPORT_FAILED","message":"private URL","retryable":false}`)) {
		t.Fatal("unsafe HTTP error accepted")
	}
}
