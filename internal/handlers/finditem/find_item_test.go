package finditem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type deviceStub struct {
	capture  func(context.Context, string) (adb.HierarchyCapture, error)
	dispatch func(context.Context, string, adb.DeviceCommand) error
}

func (d deviceStub) CaptureHierarchy(ctx context.Context, serial string) (adb.HierarchyCapture, error) {
	return d.capture(ctx, serial)
}
func (d deviceStub) Dispatch(ctx context.Context, serial string, command adb.DeviceCommand) error {
	return d.dispatch(ctx, serial, command)
}

func findCall(t *testing.T, search string) registry.Invocation {
	t.Helper()
	data, err := os.ReadFile("../../validation/testdata/find-item-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RuntimeIR map[string]struct {
			Nodes []struct{ Config, Inputs map[string]json.RawMessage }
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	node := fixture.RuntimeIR["base"].Nodes[1]
	node.Config["search"] = json.RawMessage(search)
	// The handler receives resolved scalars; source envelopes are the engine's responsibility.
	values := map[string]json.RawMessage{"containerResourceId": json.RawMessage(`"com.example.shop:id/products"`), "keyword": json.RawMessage(`"Coupon A"`)}
	return registry.Invocation{ADBSerial: "device-a", Config: node.Config, Inputs: values}
}

const searchConfig = `{"direction":"DOWN","maxScrolls":2,"searchTimeoutMs":60000,"distancePercent":65,"durationMs":300,"settleMs":0}`

func view(t *testing.T, found bool, width int) adb.HierarchyCapture {
	t.Helper()
	text := "other"
	if found {
		text = "Coupon A"
	}
	data := `<hierarchy><node resource-id="com.example.shop:id/products" bounds="[0,0][100,200]"><node class="Card" bounds="[0,0][100,90]"><node text="` + text + `" bounds="[0,0][100,30]"/></node></node></hierarchy>`
	snapshot, err := adb.ParseHierarchySnapshot(t.Context(), []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return adb.HierarchyCapture{Snapshot: snapshot, Display: image.Rect(0, 0, width, 200)}
}
func requireError(t *testing.T, err error, code string) {
	t.Helper()
	var command xerror.CommandError
	if !errors.As(err, &command) || command.Code != code || command.Retryable {
		t.Fatalf("want %s, got %v", code, err)
	}
}
func changeSearch(t *testing.T, call *registry.Invocation, key string, value any) {
	t.Helper()
	var search map[string]any
	if err := json.Unmarshal(call.Config["search"], &search); err != nil {
		t.Fatal(err)
	}
	search[key] = value
	call.Config["search"], _ = json.Marshal(search)
}

func TestFindSearchAndGeometry(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		foundAt, scrolls, captures, gestures int
		code                                 string
	}{
		{"first view", 1, 2, 1, 0, ""}, {"after two gestures", 3, 2, 3, 2, ""},
		{"zero scroll", 0, 0, 1, 0, constants.ElementNotFound}, {"unchanged views", 0, 2, 3, 2, constants.ElementNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := findCall(t, searchConfig)
			changeSearch(t, &call, "maxScrolls", tc.scrolls)
			captures, gestures := 0, 0
			h := NewFindItem(deviceStub{
				capture: func(ctx context.Context, serial string) (adb.HierarchyCapture, error) {
					captures++
					if serial != call.ADBSerial {
						t.Fatal(serial)
					}
					width := 100
					if tc.foundAt == 3 && captures > 1 {
						width = 50
					}
					return view(t, captures == tc.foundAt, width), nil
				},
				dispatch: func(_ context.Context, serial string, raw adb.DeviceCommand) error {
					gestures++
					x := 50
					if tc.foundAt == 3 && captures > 1 {
						x = 25
					}
					if serial != call.ADBSerial || raw != (adb.SwipeCommand{StartX: x, StartY: 157, EndX: x, EndY: 41, DurationMS: 300}) {
						t.Fatalf("%s %+v", serial, raw)
					}
					return nil
				},
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			out, err := h.Invoke(ctx, call)
			if captures != tc.captures || gestures != tc.gestures {
				t.Fatal(captures, gestures)
			}
			if tc.code != "" {
				requireError(t, err, tc.code)
				if out != nil {
					t.Fatal(out)
				}
				return
			}
			x, right := 50, 100
			if tc.foundAt == 3 {
				x, right = 25, 50
			}
			if err != nil || len(out) != 8 || out["x"] != x || out["y"] != 15 || out["right"] != right || out["text"] != "Coupon A" {
				t.Fatal(out, err)
			}
		})
	}
	for _, tc := range []struct {
		direction string
		want      adb.SwipeCommand
	}{
		{constants.ElementDirectionDown, adb.SwipeCommand{StartX: 50, StartY: 157, EndX: 50, EndY: 41, DurationMS: 300}},
		{constants.ElementDirectionUp, adb.SwipeCommand{StartX: 50, StartY: 41, EndX: 50, EndY: 157, DurationMS: 300}},
		{constants.ElementDirectionLeft, adb.SwipeCommand{StartX: 21, StartY: 100, EndX: 78, EndY: 100, DurationMS: 300}},
		{constants.ElementDirectionRight, adb.SwipeCommand{StartX: 78, StartY: 100, EndX: 21, EndY: 100, DurationMS: 300}},
	} {
		t.Run(tc.direction, func(t *testing.T) {
			search := elementquery.Search{Direction: tc.direction, DistancePercent: 65, DurationMS: 300}
			got, err := scrollCommand(image.Rect(0, 0, 100, 200), search)
			if err != nil || got != tc.want {
				t.Fatal(got, err)
			}
			search.DistancePercent = 100
			got, err = scrollCommand(image.Rect(0, 0, 100, 200), search)
			if err != nil || got.StartX < 5 || got.EndX >= 95 || got.StartY < 10 || got.EndY >= 190 {
				t.Fatal(got, err)
			}
			if _, err := scrollCommand(image.Rect(0, 0, 2, 2), search); err == nil {
				t.Fatal("tiny gesture accepted")
			}
		})
	}
}

func TestFindDeadlineAndFailurePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		searchMS, settleMS                  int64
		attempt, captureDelay, gestureDelay time.Duration
		found                               bool
		code                                string
		parent                              bool
	}{
		{"late match", 100, 0, time.Second, 100 * time.Millisecond, 0, true, constants.CommandTimedOut, false},
		{"capture cap", 60000, 0, time.Minute, 30 * time.Second, 0, false, constants.CommandTimedOut, false},
		{"attempt search tie", 100, 0, 100 * time.Millisecond, 100 * time.Millisecond, 0, true, "", true},
		{"gesture expires", 100, 0, time.Second, 0, 100 * time.Millisecond, false, constants.CommandTimedOut, false},
		{"search expires settling", 100, 1000, time.Second, 0, 0, false, constants.ElementNotFound, false},
		{"huge settings attempt wins", constants.MaxSafeInteger, constants.MaxSafeInteger, time.Second, 0, 0, false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				call := findCall(t, searchConfig)
				changeSearch(t, &call, "searchTimeoutMs", tc.searchMS)
				changeSearch(t, &call, "settleMs", tc.settleMS)
				captures, gestures := 0, 0
				h := NewFindItem(deviceStub{
					capture: func(context.Context, string) (adb.HierarchyCapture, error) {
						captures++
						time.Sleep(tc.captureDelay)
						return view(t, tc.found, 100), nil
					},
					dispatch: func(context.Context, string, adb.DeviceCommand) error {
						gestures++
						time.Sleep(tc.gestureDelay)
						return nil
					},
				})
				ctx, cancel := context.WithTimeout(t.Context(), tc.attempt)
				defer cancel()
				out, err := h.Invoke(ctx, call)
				if out != nil || captures != 1 || gestures > 1 {
					t.Fatal(out, err, captures, gestures)
				}
				if tc.parent {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
				} else {
					requireError(t, err, tc.code)
				}
			})
		})
	}
	for _, stage := range []string{"capture", "gesture", "cancel capture", "cancel gesture"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			failure := xerror.CommandError{Code: constants.CommandStartFailed, Message: "controlled start failure", Retryable: true}
			h := NewFindItem(deviceStub{
				capture: func(context.Context, string) (adb.HierarchyCapture, error) {
					if stage == "cancel capture" {
						cancel()
					}
					if stage == "capture" {
						return adb.HierarchyCapture{}, failure
					}
					return view(t, false, 100), nil
				},
				dispatch: func(context.Context, string, adb.DeviceCommand) error {
					if stage == "cancel gesture" {
						cancel()
						return nil
					}
					return failure
				},
			})
			out, err := h.Invoke(ctx, findCall(t, searchConfig))
			if out != nil {
				t.Fatal(out)
			}
			if stage == "cancel capture" || stage == "cancel gesture" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else {
				requireError(t, err, constants.CommandStartFailed)
			}
		})
	}
}

func TestFindInputsAndConcurrentDevices(t *testing.T) {
	for _, edit := range []func(*registry.Invocation){
		func(c *registry.Invocation) { delete(c.Inputs, "keyword") },
		func(c *registry.Invocation) { c.Inputs["extra"] = json.RawMessage(`true`) },
		func(c *registry.Invocation) { c.Inputs["keyword"] = json.RawMessage(`"\ud800"`) },
		func(c *registry.Invocation) { changeSearch(t, c, "maxScrolls", nil) },
		func(c *registry.Invocation) { c.Config["extra"] = json.RawMessage(`true`) },
	} {
		call := findCall(t, searchConfig)
		edit(&call)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		h := NewFindItem(deviceStub{capture: func(context.Context, string) (adb.HierarchyCapture, error) {
			t.Fatal("invalid input performed IO")
			return adb.HierarchyCapture{}, nil
		}})
		out, err := h.Invoke(ctx, call)
		cancel()
		requireError(t, err, constants.CommandInputUnsupported)
		if out != nil {
			t.Fatal(out)
		}
	}
	h := NewFindItem(deviceStub{capture: func(_ context.Context, serial string) (adb.HierarchyCapture, error) {
		width := 100
		if serial == "device-b" {
			width = 50
		}
		return view(t, true, width), nil
	}})
	var wg sync.WaitGroup
	for _, serial := range []string{"device-a", "device-b"} {
		call := findCall(t, searchConfig)
		call.ADBSerial = serial
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			out, err := h.Invoke(ctx, call)
			x := 50
			if serial == "device-b" {
				x = 25
			}
			if err != nil || out["x"] != x {
				t.Errorf("%s %v %v", serial, out, err)
			}
		})
	}
	wg.Wait()
}

func TestFindGeometryRecapture(t *testing.T) {
	for _, geometry := range []string{"target", "container", "ancestor"} {
		for _, recovered := range []bool{false, true} {
			t.Run(geometry+" recovered="+fmt.Sprint(recovered), func(t *testing.T) {
				captures := 0
				h := NewFindItem(deviceStub{capture: func(context.Context, string) (adb.HierarchyCapture, error) {
					captures++
					capture := view(t, true, 100)
					if captures == 1 || !recovered {
						index := 3
						if geometry == "container" {
							index = 1
						}
						if geometry == "ancestor" {
							index = 2
						}
						capture.Snapshot.Nodes[index].InvalidBounds = true
					}
					return capture, nil
				}, dispatch: func(context.Context, string, adb.DeviceCommand) error {
					t.Fatal("unresolved geometry dispatched a gesture")
					return nil
				}})
				call := findCall(t, searchConfig)
				changeSearch(t, &call, "maxScrolls", 0)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				out, err := h.Invoke(ctx, call)
				if captures != 2 {
					t.Fatal("geometry recovery is not bounded", captures)
				}
				if recovered {
					if err != nil || out["x"] != 50 {
						t.Fatal(out, err)
					}
				} else {
					requireError(t, err, constants.CommandFailed)
					var operation *xerror.OperationError
					want := constants.ElementTargetBoundsInvalid
					if geometry == "container" {
						want = constants.ElementContainerBoundsInvalid
					}
					if out != nil || !errors.As(err, &operation) || operation.Detail != want {
						t.Fatal(out, err)
					}
				}
			})
		}
	}
	for _, stop := range []string{"cancel", "search timeout", "attempt timeout"} {
		t.Run(stop, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				captures := 0
				h := NewFindItem(deviceStub{capture: func(context.Context, string) (adb.HierarchyCapture, error) {
					captures++
					capture := view(t, true, 100)
					if captures == 1 {
						capture.Snapshot.Nodes[3].InvalidBounds = true
					} else {
						if stop == "cancel" {
							cancel()
						} else if stop == "search timeout" {
							time.Sleep(100 * time.Millisecond)
						} else {
							time.Sleep(time.Second)
						}
					}
					return capture, nil
				}, dispatch: func(context.Context, string, adb.DeviceCommand) error {
					t.Fatal("recovery dispatched after stop")
					return nil
				}})
				call := findCall(t, searchConfig)
				if stop == "search timeout" {
					changeSearch(t, &call, "searchTimeoutMs", 100)
				}
				out, err := h.Invoke(ctx, call)
				if out != nil || captures != 2 {
					t.Fatal(out, err, captures)
				}
				if stop == "search timeout" {
					requireError(t, err, constants.CommandTimedOut)
				} else if stop == "cancel" {
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				} else if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			})
		})
	}
}
