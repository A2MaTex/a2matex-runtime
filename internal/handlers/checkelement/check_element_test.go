package checkelement

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outcomes"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type queryFunc func(context.Context, string, string) (adb.ElementQueryResult, error)

func (f queryFunc) QueryElement(ctx context.Context, serial, id string) (adb.ElementQueryResult, error) {
	return f(ctx, serial, id)
}
func call(wait string) registry.Invocation {
	inputs := map[string]json.RawMessage{"selector_id": json.RawMessage(`"com.example:id/submit"`)}
	if wait != "" {
		inputs["waitMs"] = json.RawMessage(wait)
	}
	return registry.Invocation{ADBSerial: "emulator-5554", Inputs: inputs}
}
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var cmd xerror.CommandError
	if !errors.As(err, &cmd) || cmd.Code != code || cmd.Retryable {
		t.Fatalf("want %s, got %v", code, err)
	}
}
func TestCheckElementInputsAndSingleQuery(t *testing.T) {
	for _, tc := range []struct {
		wait    string
		matches int
		id      string
	}{{"", 0, "com.example:id/submit"}, {"0", 0, "homeLazyColumn"}, {"0", 1, "homeLazyColumn"}, {"0", 2, "  Tiếng Việt 🐱  "}, {"1000.0", 1, "com.example:id/submit"}, {"1e3", 1, "com.example:id/submit"}, {"300000", 1, "com.example:id/submit"}} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		calls := 0
		h := NewCheckElement(queryFunc(func(got context.Context, serial, id string) (adb.ElementQueryResult, error) {
			calls++
			if serial != "emulator-5554" || id != tc.id {
				t.Fatal("incorrect query identity")
			}
			if deadline, ok := got.Deadline(); !ok || time.Until(deadline) > time.Second {
				t.Fatal("query escaped attempt deadline")
			}
			return adb.ElementQueryResult{VisibleMatches: tc.matches}, nil
		}))
		request := call(tc.wait)
		request.Inputs["selector_id"], _ = json.Marshal(tc.id)
		out, err := h.Invoke(ctx, request)
		cancel()
		if err != nil || len(out) != 1 || out["exists"] != (tc.matches > 0) || calls != 1 {
			t.Fatalf("%+v: %v %v calls=%d", tc, out, err, calls)
		}
	}
	h := NewCheckElement(queryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
		t.Fatal("invalid input queried")
		return adb.ElementQueryResult{}, nil
	}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, raw := range []string{`null`, `"1000"`, `true`, `-1`, `0.1`, `300001`, `1e309`} {
		out, err := h.Invoke(ctx, call(raw))
		requireCode(t, err, constants.CommandInputUnsupported)
		if out != nil {
			t.Fatal(out)
		}
	}
	for _, change := range []func(*registry.Invocation){
		func(c *registry.Invocation) {
			c.Config = map[string]json.RawMessage{"targetMode": json.RawMessage(`"SELECTOR_ID"`)}
		},
		func(c *registry.Invocation) { delete(c.Inputs, "selector_id") },
		func(c *registry.Invocation) { c.Inputs["extra"] = json.RawMessage(`0`) },
		func(c *registry.Invocation) { c.Inputs["selector_id"] = json.RawMessage(`null`) },
		func(c *registry.Invocation) { c.Inputs["selector_id"] = json.RawMessage(`true`) },
		func(c *registry.Invocation) { c.Inputs["selector_id"] = json.RawMessage(`""`) },
		func(c *registry.Invocation) { c.Inputs["selector_id"] = json.RawMessage(`"\ud800"`) },
	} {
		c := call("")
		change(&c)
		_, err := h.Invoke(ctx, c)
		requireCode(t, err, constants.CommandInputUnsupported)
	}
	if _, err := h.Invoke(t.Context(), call("")); err == nil {
		t.Fatal("missing deadline accepted")
	}
	c := call("")
	c.ADBSerial = ""
	_, err := h.Invoke(ctx, c)
	requireCode(t, err, constants.InternalError)
}
func TestCheckElementPollingAndDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name, wait, mode string
		parent, elapsed  time.Duration
		calls            int
		exists           bool
		code, reason     string
	}{
		{name: "gap after completed query", wait: "10000", mode: "appear", elapsed: 4 * time.Second, calls: 2, exists: true},
		{name: "expiry between probes", wait: "2500", mode: "absent", elapsed: 2500 * time.Millisecond, calls: 1},
		{name: "expiry during later query", wait: "5000", mode: "later_block", elapsed: 5 * time.Second, calls: 2},
		{name: "late match discarded", wait: "5000", mode: "later_late_match", elapsed: 5 * time.Second, calls: 2},
		{name: "no completed observation", wait: "1000", mode: "block", elapsed: time.Second, calls: 1, code: constants.CommandTimedOut, reason: "search_observation_timed_out"},
		{name: "late first match discarded", wait: "1000", mode: "late_match", elapsed: time.Second, calls: 1, code: constants.CommandTimedOut, reason: "search_observation_timed_out"},
		{name: "single probe cap", wait: "", mode: "block", elapsed: 30 * time.Second, calls: 1, code: constants.CommandTimedOut, reason: "capture_timed_out"},
		{name: "capture cap after absence", wait: "60000", mode: "later_block", elapsed: 32 * time.Second, calls: 2, code: constants.CommandTimedOut, reason: "capture_timed_out"},
		{name: "attempt beats search", wait: "10000", mode: "block", parent: time.Second, elapsed: time.Second, calls: 1, code: constants.NodeTimedOut},
		{name: "attempt search tie", wait: "1000", mode: "block", parent: time.Second, elapsed: time.Second, calls: 1, code: constants.NodeTimedOut},
		{name: "search capture tie without observation", wait: "30000", mode: "block", elapsed: 30 * time.Second, calls: 1, code: constants.CommandTimedOut, reason: "search_observation_timed_out"},
		{name: "search capture tie after absence", wait: "32000", mode: "later_block", elapsed: 32 * time.Second, calls: 2},
		{name: "maximum bounded search", wait: "300000", mode: "instant_absent", elapsed: 300 * time.Second, calls: 150},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent := tc.parent
				if parent == 0 {
					parent = 6 * time.Minute
				}
				ctx, cancel := context.WithTimeout(t.Context(), parent)
				defer cancel()
				started := time.Now()
				calls := 0
				var starts []time.Duration
				h := NewCheckElement(queryFunc(func(probe context.Context, _, _ string) (adb.ElementQueryResult, error) {
					calls++
					starts = append(starts, time.Since(started))
					switch tc.mode {
					case "appear":
						time.Sleep(time.Second)
						if calls == 2 {
							return adb.ElementQueryResult{VisibleMatches: 1}, nil
						}
					case "absent":
						time.Sleep(time.Second)
					case "block", "late_match":
						<-probe.Done()
						if tc.mode == "late_match" {
							return adb.ElementQueryResult{VisibleMatches: 1}, nil
						}
						return adb.ElementQueryResult{}, probe.Err()
					case "later_block", "later_late_match":
						if calls > 1 {
							<-probe.Done()
							if tc.mode == "later_late_match" {
								return adb.ElementQueryResult{VisibleMatches: 1}, nil
							}
							return adb.ElementQueryResult{}, probe.Err()
						}
					}
					return adb.ElementQueryResult{}, nil
				}))
				out, err := h.Invoke(ctx, call(tc.wait))
				if calls != tc.calls || time.Since(started) != tc.elapsed {
					t.Fatalf("calls %d elapsed %v; want %d %v", calls, time.Since(started), tc.calls, tc.elapsed)
				}
				if tc.mode == "appear" && starts[1] != 3*time.Second {
					t.Fatalf("overlapping/catch-up query: %v", starts)
				}
				if tc.code == "" {
					if err != nil || out["exists"] != tc.exists {
						t.Fatalf("%v %v", out, err)
					}
					return
				}
				if out != nil {
					t.Fatal(out)
				}
				if tc.code == constants.NodeTimedOut {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
					return
				}
				requireCode(t, err, tc.code)
				var op *xerror.OperationError
				if !errors.As(err, &op) || op.Detail != tc.reason || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("wrong expiry cause: %v", err)
				}
				normalized := outcomes.Normalize(t.Context(), invocation.Observation{HandlerError: err}, nil, nil)
				if normalized.Status != constants.ExecutionTimedOut || normalized.Error == nil || normalized.Error.Code != constants.CommandTimedOut {
					t.Fatalf("%+v", normalized)
				}
			})
		})
	}
}
func TestCheckElementFailureAndCancellation(t *testing.T) {
	for _, mode := range []string{"transport_after_absence", "independent_timeout", "cancel_gap", "cancel_capture"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				calls := 0
				transport := xerror.CommandError{Code: constants.DeviceDisconnected, Message: "Android device disconnected"}
				if mode == "cancel_gap" || mode == "cancel_capture" {
					timer := time.AfterFunc(500*time.Millisecond, cancel)
					defer timer.Stop()
				}
				h := NewCheckElement(queryFunc(func(probe context.Context, _, _ string) (adb.ElementQueryResult, error) {
					calls++
					switch mode {
					case "transport_after_absence":
						if calls > 1 {
							time.Sleep(2 * time.Second)
							return adb.ElementQueryResult{}, transport
						}
					case "independent_timeout":
						return adb.ElementQueryResult{}, context.DeadlineExceeded
					case "cancel_capture":
						<-probe.Done()
						return adb.ElementQueryResult{}, probe.Err()
					}
					return adb.ElementQueryResult{}, nil
				}))
				out, err := h.Invoke(ctx, call("3000"))
				if out != nil || err == nil {
					t.Fatalf("%v %v", out, err)
				}
				switch mode {
				case "transport_after_absence":
					if calls != 2 || !errors.Is(err, transport) {
						t.Fatal(err)
					}
				case "independent_timeout":
					if calls != 1 || !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
				default:
					if calls != 1 || !errors.Is(err, context.Canceled) {
						t.Fatalf("calls %d %v", calls, err)
					}
				}
			})
		})
	}
}
func TestCheckElementConcurrentDevices(t *testing.T) {
	h := NewCheckElement(queryFunc(func(_ context.Context, serial, _ string) (adb.ElementQueryResult, error) {
		if serial == "emulator-5554" {
			return adb.ElementQueryResult{VisibleMatches: 2}, nil
		}
		return adb.ElementQueryResult{}, nil
	}))
	var wg sync.WaitGroup
	for _, serial := range []string{"emulator-5554", "emulator-5556"} {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			c := call("0")
			c.ADBSerial = serial
			out, err := h.Invoke(ctx, c)
			if err != nil || out["exists"] != (serial == "emulator-5554") {
				t.Errorf("%v %v", out, err)
			}
		})
	}
	wg.Wait()
}
