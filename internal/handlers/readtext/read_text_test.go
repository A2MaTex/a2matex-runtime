package readtext

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type queryFunc func(context.Context, string, string) (adb.ElementQueryResult, error)

func (f queryFunc) QueryElement(ctx context.Context, serial, id string) (adb.ElementQueryResult, error) {
	return f(ctx, serial, id)
}
func invocation() registry.Invocation {
	return registry.Invocation{ADBSerial: "emulator-5554", Inputs: map[string]json.RawMessage{"selector_id": json.RawMessage(`"com.example:id/balance"`)}}
}
func TestReadTextResults(t *testing.T) {
	for _, tc := range []struct {
		name, id     string
		matches      int
		text, reason string
	}{
		{"exact", "com.example:id/balance", 1, " 1,250 & vàng ", ""}, {"empty", "homeLazyColumn", 1, "", ""},
		{"missing", "homeLazyColumn", 0, "", "element_not_found"}, {"ambiguous", "  Tiếng Việt 🐱  ", 2, "private text", "element_ambiguous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := 0
			h := NewReadText(queryFunc(func(got context.Context, serial, id string) (adb.ElementQueryResult, error) {
				calls++
				if got != ctx || serial != "emulator-5554" || id != tc.id {
					t.Fatal("incorrect query arguments")
				}
				return adb.ElementQueryResult{VisibleMatches: tc.matches, Text: tc.text}, nil
			}))
			call := invocation()
			call.Inputs["selector_id"], _ = json.Marshal(tc.id)
			out, err := h.Invoke(ctx, call)
			if calls != 1 {
				t.Fatal("must query once")
			}
			if tc.reason == "" {
				if err != nil || len(out) != 1 || out["text"] != tc.text {
					t.Fatalf("%v %v", out, err)
				}
				return
			}
			var cmd xerror.CommandError
			var op *xerror.OperationError
			if out != nil || !errors.As(err, &cmd) || cmd.Code != constants.CommandFailed || !errors.As(err, &op) || op.Detail != tc.reason {
				t.Fatalf("%v %v", out, err)
			}
		})
	}
}
func TestReadTextGuardsAndCancellation(t *testing.T) {
	calls := 0
	h := NewReadText(queryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
		calls++
		return adb.ElementQueryResult{}, nil
	}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, raw := range []string{`null`, `true`, `{}`, `""`, `"\ud800"`} {
		call := invocation()
		call.Inputs["selector_id"] = json.RawMessage(raw)
		_, err := h.Invoke(ctx, call)
		var cmd xerror.CommandError
		if !errors.As(err, &cmd) || cmd.Code != constants.CommandInputUnsupported {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, change := range []func(*registry.Invocation){
		func(c *registry.Invocation) {
			c.Config = map[string]json.RawMessage{"targetMode": json.RawMessage(`"SELECTOR_ID"`)}
		},
		func(c *registry.Invocation) { delete(c.Inputs, "selector_id") },
		func(c *registry.Invocation) { c.Inputs["waitMs"] = json.RawMessage(`0`) },
		func(c *registry.Invocation) { c.ADBSerial = "" },
	} {
		call := invocation()
		change(&call)
		if _, err := h.Invoke(ctx, call); err == nil {
			t.Fatal("invalid invocation accepted")
		}
	}
	if _, err := h.Invoke(t.Context(), invocation()); err == nil {
		t.Fatal("missing deadline accepted")
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := h.Invoke(cancelled, invocation()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("queried invalid input")
	}
	transport := xerror.CommandError{Code: constants.DeviceDisconnected, Message: "device disconnected"}
	h = NewReadText(queryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
		return adb.ElementQueryResult{}, transport
	}))
	if _, err := h.Invoke(ctx, invocation()); !errors.Is(err, transport) {
		t.Fatal(err)
	}
	h = NewReadText(queryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
		cancel()
		return adb.ElementQueryResult{VisibleMatches: 1, Text: "discard"}, nil
	}))
	if out, err := h.Invoke(ctx, invocation()); out != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v %v", out, err)
	}
}
func TestReadTextConcurrentDevices(t *testing.T) {
	h := NewReadText(queryFunc(func(_ context.Context, serial, _ string) (adb.ElementQueryResult, error) {
		return adb.ElementQueryResult{VisibleMatches: 1, Text: serial}, nil
	}))
	var wg sync.WaitGroup
	for _, serial := range []string{"emulator-5554", "emulator-5556"} {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			call := invocation()
			call.ADBSerial = serial
			out, err := h.Invoke(ctx, call)
			if err != nil || out["text"] != serial {
				t.Errorf("%v %v", out, err)
			}
		})
	}
	wg.Wait()
}
