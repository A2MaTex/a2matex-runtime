package execution

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestJ13PublicEventContract(t *testing.T) {
	const group = "10000000-0000-4000-8000-000000000001"
	const device = "10000000-0000-4000-8000-000000000002"
	const session = "10000000-0000-4000-8000-000000000003"
	now := time.Now().UTC().Truncate(time.Millisecond)
	view := AuthorizationView{group, "ACTIVE", session, session, 1, now.Format(constants.ExecutionTimestampLayout), now.Add(time.Minute).Format(constants.ExecutionTimestampLayout)}
	data, _ := json.Marshal(view)
	event := PendingEvent{Type: constants.EventAuthorizationStateChanged, RunGroupID: group, OccurredAt: now, Payload: data}
	if !ValidEvent(event) {
		t.Fatal("closed authorization view rejected")
	}
	for _, tc := range []struct {
		name   string
		change func(*PendingEvent)
	}{
		{"private field", func(e *PendingEvent) {
			e.Payload = []byte(strings.TrimSuffix(string(data), "}") + `,"lease":"private"}`)
		}},
		{"foreign execution", func(e *PendingEvent) { e.RunGroupID = device }},
		{"device correlation", func(e *PendingEvent) { e.DeviceExecutionID = device }},
		{"noninteger", func(e *PendingEvent) {
			e.Payload = []byte(strings.Replace(string(data), `"sequence":1`, `"sequence":1.5`, 1))
		}},
		{"unknown phase", func(e *PendingEvent) { e.Payload = []byte(strings.Replace(string(data), "ACTIVE", "EXPIRING", 1)) }},
		{"duplicate public key", func(e *PendingEvent) {
			e.Payload = []byte(strings.TrimSuffix(string(data), "}") + `,"state":"ACTIVE"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := event
			tc.change(&copy)
			if ValidEvent(copy) {
				t.Fatal("invalid view accepted")
			}
		})
	}
	for _, tc := range []struct {
		kind, device, payload string
		visible               bool
	}{
		{constants.EventPublisherMessage, device, `{"outcome":"SUCCESS","message":"Đã gửi 👋"}`, true},
		{constants.EventDeviceStateChanged, device, `{"status":"FAILED","nextNodeId":null,"error":{"code":"COMMAND_FAILED","message":"private package/selector","retryable":false}}`, true},
		{constants.EventRunGroupStateChanged, "", `{"status":"SUCCEEDED"}`, true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			projected, visible, err := ProjectProductEvent(Event{Product: true, Cursor: "2", Type: tc.kind, OccurredAt: now.Format(constants.ExecutionTimestampLayout), RunGroupID: group, DeviceExecutionID: tc.device, Payload: json.RawMessage(tc.payload)})
			if err != nil || visible != tc.visible {
				t.Fatal(projected, visible, err)
			}
			raw, _ := json.Marshal(projected)
			for _, private := range []string{"nodeId", "nodeAttemptId", "nextNodeId", "private package/selector"} {
				if strings.Contains(string(raw), private) {
					t.Fatal("disclosure", string(raw))
				}
			}
		})
	}
}
