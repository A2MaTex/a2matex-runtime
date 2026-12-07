package productrun_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	productapi "github.com/A2MaTex/a2matex-runtime/internal/api/productruns"
	"github.com/gin-gonic/gin"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/services/eventdelivery"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	compiler "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type countingProductSink struct{}

func (countingProductSink) Deliver(context.Context, execution.Event) error { return nil }
func (countingProductSink) Idle(ctx context.Context) error                 { return ctx.Err() }

// This short check measures the in-process HTTP read, not Android or sustained capacity.
func TestJ13ShortObservationMeasurements(t *testing.T) {
	f := setup(t, false, true)
	r := f.request(t, 5*time.Minute, 2)
	started, err := f.service.Start(t.Context(), r)
	must(t, err)
	waitSignal(t, f.entered)
	waitSignal(t, f.entered)
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.GET("/product-runs/:runGroupId/authorization", productapi.NewHandler(f.service).Authorization)
	after, err := execution.ParseEventCursor(started.Snapshot.Cursor)
	must(t, err)
	for _, readers := range []int{0, 1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, readers)
		for i := 0; i < readers; i++ {
			session, err := eventdelivery.New(f.repo).PrepareProduct(ctx, &after)
			must(t, err)
			go func() { _, err := session.Run(ctx, countingProductSink{}); done <- err }()
		}
		before, err := f.repo.EventWatermark(t.Context())
		must(t, err)
		samples := make([]time.Duration, 100)
		for i := range samples {
			request := httptest.NewRequest("GET", "/product-runs/"+started.Snapshot.RunGroup.ID+"/authorization", nil)
			out := httptest.NewRecorder()
			began := time.Now()
			router.ServeHTTP(out, request)
			samples[i] = time.Since(began)
			if out.Code != 200 || out.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(out.Code, out.Body.String())
			}
		}
		slices.Sort(samples)
		state, err := f.repo.EventWatermark(t.Context())
		must(t, err)
		if state != before {
			t.Fatal("observation wrote journal rows")
		}
		cancel()
		for i := 0; i < readers; i++ {
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
		var bytes int64
		for _, suffix := range []string{"", "-wal"} {
			if info, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "a2matex", "runtime", "execution.sqlite3") + suffix); err == nil {
				bytes += info.Size()
			}
		}
		t.Logf("Product readers=%d HTTP reads=%d p95=%s DB+WAL=%d bytes journal delta=0", readers, len(samples), samples[94], bytes)
		if samples[94] > 250*time.Millisecond {
			t.Fatal("authorization read exceeded 250 ms short-workload budget")
		}
	}
	_, _, err = f.service.Action(t.Context(), started.Snapshot.RunGroup.ID, constants.RunActionCancel)
	mustTransition(t, err)
	f.wait(t, started.Snapshot.RunGroup.ID, constants.ExecutionCancelled)
}

func TestJ13CombinedProtectedObservation(t *testing.T) {
	for _, absent := range []bool{false, true} {
		t.Run(map[bool]string{false: "repeated visits", true: "one device absent"}[absent], func(t *testing.T) {
			f := setup(t, false, false)
			var mu sync.Mutex
			queries := map[string]int{}
			f.query = func(ctx context.Context, serial, selector string) (adb.ElementQueryResult, error) {
				mu.Lock()
				defer mu.Unlock()
				queries[serial]++
				if selector != "org.test:id/private" {
					return adb.ElementQueryResult{}, errors.New("unexpected selector")
				}
				if absent && serial == "device-b" {
					return adb.ElementQueryResult{}, nil
				}
				text := "private text"
				if queries[serial] >= 4 {
					text = "done"
				}
				return adb.ElementQueryResult{VisibleMatches: 1, Text: text}, ctx.Err()
			}
			raw, err := os.ReadFile("../../../examples/t23/compile-integrated-loop.json")
			must(t, err)
			var body struct {
				EditorGraph map[string]any `json:"editorGraph"`
			}
			must(t, json.Unmarshal(raw, &body))
			for _, node := range body.EditorGraph["nodes"].([]any) {
				for key, rawBinding := range node.(map[string]any)["bindings"].(map[string]any) {
					binding := rawBinding.(map[string]any)
					if binding["kind"] == "WORKFLOW_INPUT" {
						value := "done"
						if binding["inputName"] == "resourceId" {
							value = "org.test:id/private"
						}
						node.(map[string]any)["bindings"].(map[string]any)[key] = map[string]any{"kind": "LITERAL", "value": value}
					}
				}
			}
			graph, err := json.Marshal(body.EditorGraph)
			must(t, err)
			catalog, err := nodecontract.NewDefaultRegistry()
			must(t, err)
			compiled, err := compiler.New(catalog).Compile(graph, []byte(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`))
			must(t, err)
			if len(compiled.RuntimeIR) == 0 {
				t.Fatal(compiled.Validation)
			}
			f.workflowChange = func(doc map[string]any) {
				clear(doc)
				must(t, json.Unmarshal(compiled.RuntimeIR, &doc))
				for _, raw := range doc["nodes"].([]any) {
					node := raw.(map[string]any)
					node["timeoutMs"] = 1000
					if node["type"] == "android.check_element" {
						node["inputs"].(map[string]any)["waitMs"] = map[string]any{"source": "LITERAL", "value": 0}
					}
				}
			}
			f.install(t, true)
			request := f.request(t, time.Minute, 2)
			started, err := f.service.Start(t.Context(), request)
			must(t, err)
			final := f.wait(t, started.Snapshot.RunGroup.ID, constants.ExecutionSucceeded)
			if final.Authorization.State != "ENDED" {
				t.Fatal(final.Authorization)
			}
			after, err := execution.ParseEventCursor(started.Snapshot.Cursor)
			must(t, err)
			stream, err := eventdelivery.New(f.repo).PrepareProduct(t.Context(), &after)
			must(t, err)
			sink := &capturedProductSink{}
			_, err = stream.Run(t.Context(), sink)
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			wanted := 20
			if absent {
				wanted = 15
			}
			if sink.messages != wanted || sink.ended != 1 {
				t.Fatal("missing final outcomes", sink.messages, sink.ended)
			}
			var required, ended, private int
			must(t, f.store.DB().QueryRow(`SELECT sum(event_type='AUTHORIZATION_RENEWAL_REQUIRED'),sum(event_type='AUTHORIZATION_STATE_CHANGED' AND json_extract(payload_json,'$.state')='ENDED'),sum(event_type='PUBLISHER_MESSAGE' AND (instr(payload_json,'private text')>0 OR instr(payload_json,'org.test')>0)) FROM execution_events WHERE run_group_id=?`, started.Snapshot.RunGroup.ID).Scan(&required, &ended, &private))
			if private != 0 {
				t.Fatal("query disclosure")
			}

			if required != 0 || ended != 1 {
				t.Fatal("authorization grew per visit", required, ended)
			}
		})
	}
}
