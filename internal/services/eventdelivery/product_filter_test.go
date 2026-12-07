package eventdelivery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestJ13ProductProjectionAndRepeatedMessages(t *testing.T) {
	const group = "10000000-0000-4000-8000-000000000001"
	const device = "10000000-0000-4000-8000-000000000002"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stamp := time.Now().UTC().Format(constants.ExecutionTimestampLayout)
	page := execution.EventPage{State: execution.EventStreamState{Watermark: 5}}
	for _, entry := range []struct {
		cursor        string
		product       bool
		kind, payload string
	}{
		{"2", false, constants.EventPublisherMessage, `{"outcome":"SUCCESS","message":"Development secret"}`},
		{"3", true, constants.EventPublisherMessage, `{"outcome":"SUCCESS","message":"Done"}`},
		{"4", true, constants.EventPublisherMessage, `{"outcome":"SUCCESS","message":"Done"}`},
		{"5", true, constants.EventDeviceStateChanged, `{"status":"RUNNING","nextNodeId":"private-node"}`},
	} {
		page.Events = append(page.Events, execution.Event{Cursor: entry.cursor, Product: entry.product, Type: entry.kind, OccurredAt: stamp, RunGroupID: group, DeviceExecutionID: device, Payload: json.RawMessage(entry.payload)})
	}
	session := &Session{service: &Service{}, after: 1, page: page, product: true}
	var received []execution.Event
	cursor, err := session.Run(ctx, &productSink{deliver: func(e execution.Event) { received = append(received, e) }, idle: cancel})
	if err == nil || cursor != 5 || len(received) != 3 || received[0].Cursor != "3" || received[1].Cursor != "4" {
		t.Fatal(cursor, received, err)
	}
	raw, _ := json.Marshal(received)
	if strings.Contains(string(raw), "private-node") || strings.Contains(string(raw), "Development secret") || strings.Contains(string(raw), "nextNodeId") {
		t.Fatal(string(raw))
	}
}

// A hidden-only full page must advance its scan cursor without delivering a frame.
func TestProductRowsSuppressedAndScanCursorAdvances(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := &Session{after: 1, page: execution.EventPage{Events: []execution.Event{{Cursor: "2", Product: true}, {Cursor: "3", Product: false}, {Cursor: "4", Product: true}}, State: execution.EventStreamState{Watermark: 4}}}
	for i := range session.page.Events {
		session.page.Events[i].Type = constants.EventPublisherMessage
	}
	// Once this prepared page is drained the observer wait sees cancellation.
	session.service = &Service{}
	delivered := []string{}
	cursor, err := session.Run(ctx, &productSink{deliver: func(e execution.Event) { delivered = append(delivered, e.Cursor) }, idle: cancel})
	if err == nil || cursor != 4 || len(delivered) != 1 || delivered[0] != "3" {
		t.Fatal(cursor, err, delivered)
	}
}

type productSink struct {
	deliver func(execution.Event)
	idle    func()
}

func (s *productSink) Deliver(_ context.Context, e execution.Event) error { s.deliver(e); return nil }
func (s *productSink) Idle(context.Context) error                         { s.idle(); return context.Canceled }
