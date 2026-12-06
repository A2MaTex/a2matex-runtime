package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
)

const (
	t23Start      = "10000000-0000-4000-8000-000000000001"
	t23Tap        = "10000000-0000-4000-8000-000000000002"
	t23Check      = "10000000-0000-4000-8000-000000000003"
	t23Read       = "10000000-0000-4000-8000-000000000005"
	t23Exit       = "10000000-0000-4000-8000-000000000007"
	t23Missing    = "10000000-0000-4000-8000-000000000008"
	t23End        = "10000000-0000-4000-8000-000000000009"
	t23Cycles     = 3
	t23Visits     = 20
	t23Messages   = 14
	t23TraceLimit = 512
)

func t23Workload(t *testing.T, forever, messages bool) t11Workload {
	t.Helper()
	path := "../../examples/t23/compile-integrated-loop.json"
	inputs := json.RawMessage(`{"resourceId":"com.example:id/value","finishText":"done"}`)
	if forever {
		path = "../../examples/t23/compile-forever-loop.json"
		inputs = json.RawMessage(`{"resourceId":"com.example:id/value"}`)
	}
	source, err := os.ReadFile(path)
	t11Require(t, err)
	w := t11Workload{source: source, inputs: inputs, messages: messages}
	if !forever {
		w.configure = func(d *t11Device) { d.finishAfter = t23Cycles }
	}
	if !messages {
		w = t23Edit(t, w, func(graph map[string]any) {
			for _, value := range graph["nodes"].([]any) {
				delete(value.(map[string]any), "messages")
			}
		})
	}
	return w
}

func t23Edit(t *testing.T, w t11Workload, edit func(map[string]any)) t11Workload {
	t.Helper()
	var request map[string]any
	t11Require(t, json.Unmarshal(w.source, &request))
	edit(request["editorGraph"].(map[string]any))
	var err error
	w.source, err = json.Marshal(request)
	t11Require(t, err)
	return w
}

func t23Node(t *testing.T, graph map[string]any, id string) map[string]any {
	t.Helper()
	for _, value := range graph["nodes"].([]any) {
		node := value.(map[string]any)
		if node["id"] == id {
			return node
		}
	}
	t.Fatal("acceptance graph node missing", id)
	return nil
}

func t23Settled(t *testing.T, f *t11Fixture, status string) execution.Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), t11RequestTimeout)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var snapshot execution.Snapshot
		t11Require(t, f.http(ctx, http.MethodGet, "/runs/"+f.snapshot.RunGroup.ID, nil, &snapshot, http.StatusOK, "snapshot"))
		if snapshot.RunGroup.Status == status {
			return snapshot
		}
		if snapshot.RunGroup.FinishedAt != nil {
			t.Fatalf("unexpected terminal state while waiting for %s: %+v", status, snapshot)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %+v", status, snapshot)
		case <-ticker.C:
		}
	}
}

// A short acceptance trace only: long measurement streams use counters, not slices.
func t23Replay(t *testing.T, f *t11Fixture, after, until string) []execution.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), t11RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server.URL+"/api/v1/events", nil)
	t11Require(t, err)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Last-Event-ID", after)
	response, err := f.client.Do(req)
	t11Require(t, err)
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		t.Fatal(response.StatusCode)
	}
	var trace []execution.Event
	cursor, err := t11ReadEvents(ctx, response.Body, false, after, func(event execution.Event) {
		if len(trace) == t23TraceLimit {
			cancel()
			return
		}
		trace = append(trace, event)
		if event.Cursor == until {
			cancel()
		}
	})
	if cursor != until || len(trace) == t23TraceLimit {
		t.Fatalf("incomplete/oversized replay: %s, %v", cursor, err)
	}
	return trace
}

func t23Count(t *testing.T, f *t11Fixture, query string, args ...any) int {
	t.Helper()
	var n int
	t11Require(t, f.store.DB().QueryRowContext(t.Context(), query, args...).Scan(&n))
	return n
}
