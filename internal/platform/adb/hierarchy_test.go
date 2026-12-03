package adb

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/config"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/processrunner"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestFindSelectorPoint(t *testing.T) {
	const id = "com.example:id/confirm"
	const node = `<node resource-id="com.example:id/confirm" bounds="[-40,20][120,100]"/>`
	for _, test := range []struct {
		name, body string
		wrap       bool
		success    bool
	}{
		{"one clipped match", node, true, true},
		{"case sensitive", `<node resource-id="com.example:id/Confirm" bounds="[0,0][2,2]"/>`, true, false},
		{"duplicate", node + node, true, false},
		{"duplicate with hidden", node + `<node resource-id="com.example:id/confirm" visible-to-user="false"/>`, true, false},
		{"hidden ancestor", `<node visible-to-user="false">` + node + `</node>`, true, false},
		{"outside display", `<node resource-id="com.example:id/confirm" bounds="[-40,20][-1,100]"/>`, true, false},
		{"malformed bounds", `<node resource-id="com.example:id/confirm" bounds="[0,0][1,x]"/>`, true, false},
		{"empty bounds", `<node resource-id="com.example:id/confirm" bounds="[0,0][0,2]"/>`, true, false},
		{"malformed XML", `<hierarchy>` + node + `<node>`, false, false},
		{"two documents", `<hierarchy>` + node + `</hierarchy><hierarchy/>`, false, false},
		{"directive", `<!DOCTYPE hierarchy><hierarchy>` + node + `</hierarchy>`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := test.body
			if test.wrap {
				data = `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?><hierarchy rotation="0">` + data + `</hierarchy>`
			}
			point, err := findSelectorPoint(t.Context(), []byte(data), id, DisplaySize{1080, 1920})
			if test.success {
				if err != nil || point != (TapCommand{60, 60}) {
					t.Fatalf("point = %+v, error = %v", point, err)
				}
			} else {
				assertCommandError(t, err, constants.CommandFailed, false)
			}
		})
	}
	assertCommandError(t, parseHierarchyTestError(t.Context(), bytes.Repeat([]byte(" "), constants.AndroidHierarchyMaxBytes+1)), constants.CommandFailed, false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := parseHierarchyTestError(ctx, []byte("<hierarchy/>")); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", err)
	}
}

func parseHierarchyTestError(ctx context.Context, data []byte) error {
	_, err := findSelectorPoint(ctx, data, "com.example:id/confirm", DisplaySize{1080, 1920})
	return err
}

func TestHierarchyReadSkipsCleanupAfterCancellation(t *testing.T) {
	resolver := NewResolver(config.ADBConfig{})
	resolver.verified.Executable = "verified executable"
	ctx, cancel := context.WithTimeout(t.Context(), constants.ADBReadinessTimeout)
	defer cancel()
	var calls int
	resolver.run = func(_ context.Context, _ string, args []string, _ time.Duration) processrunner.Result {
		calls++
		code := 0
		if calls == 2 {
			cancel()
			return processrunner.Result{Outcome: processrunner.Cancelled}
		}
		return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &code}
	}
	_, err := NewDispatcher(resolver).QueryElement(ctx, "emulator-5554", "com.example:id/value")
	if !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatalf("error = %v, invocations = %d, want cancelled after two invocations", err, calls)
	}
}

func TestParseHierarchyQuery(t *testing.T) {
	const id = "com.example:id/value"
	const value = `<node resource-id="com.example:id/value" text=" 1,250 &amp; vàng "/>`
	for _, test := range []struct {
		name, body string
		want       ElementQueryResult
		invalid    bool
	}{
		{"text and entities", value, ElementQueryResult{1, " 1,250 & vàng "}, false},
		{"empty text", `<node resource-id="com.example:id/value" text=""/>`, ElementQueryResult{1, ""}, false},
		{"no text fallback", `<node resource-id="com.example:id/value" content-desc="not text"/>`, ElementQueryResult{1, ""}, false},
		{"absent", `<node resource-id="com.example:id/other"/>`, ElementQueryResult{}, false},
		{"case sensitive", `<node resource-id="com.example:id/Value"/>`, ElementQueryResult{}, false},
		{"hidden", `<node resource-id="com.example:id/value" visible-to-user="false"/>`, ElementQueryResult{}, false},
		{"hidden parent", `<node visible-to-user="false"><node resource-id="com.example:id/value" visible-to-user="true"/></node>`, ElementQueryResult{}, false},
		{"one visible and hidden", `<node resource-id="com.example:id/value" visible-to-user="false"/>` + value, ElementQueryResult{1, " 1,250 & vàng "}, false},
		{"saturated duplicates", value + value + value, ElementQueryResult{2, ""}, false},
		{"disabled still present", `<node resource-id="com.example:id/value" enabled="false" bounds="[0,0][0,0]"/>`, ElementQueryResult{1, ""}, false},
		{"invalid suffix after match", value + `<node>`, ElementQueryResult{}, true},
		{"duplicate text", `<node resource-id="com.example:id/value" text="one" text="two"/>`, ElementQueryResult{}, true},
		{"invalid visibility", `<node resource-id="com.example:id/value" visible-to-user="yes"/>`, ElementQueryResult{}, true},
		{"invalid UTF8", value + "\xff", ElementQueryResult{}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			match, err := parseHierarchy(t.Context(), []byte("<hierarchy>"+test.body+"</hierarchy>"), id)
			if test.invalid {
				assertCommandError(t, err, constants.CommandFailed, false)
				if match != (hierarchyMatch{}) {
					t.Fatal("invalid hierarchy exposed a partial match")
				}
				return
			}
			got := ElementQueryResult{match.visibleMatches, match.text}
			if err != nil || got != test.want {
				t.Fatalf("result = %#v, error = %v; want %#v", got, err, test.want)
			}
		})
	}
}

func TestQueryElementRejectsInvalidCallsBeforeADB(t *testing.T) {
	resolver := NewResolver(config.ADBConfig{})
	resolver.run = func(context.Context, string, []string, time.Duration) processrunner.Result {
		t.Fatal("invalid query invoked ADB")
		return processrunner.Result{}
	}
	device := NewDispatcher(resolver)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := device.QueryElement(ctx, "emulator-5554", "com.example:id/value/other")
	assertCommandError(t, err, constants.CommandInputUnsupported, false)
	_, err = device.QueryElement(ctx, "invalid serial", "com.example:id/value")
	assertCommandError(t, err, constants.InternalError, false)
	_, err = device.QueryElement(context.Background(), "emulator-5554", "com.example:id/value")
	assertCommandError(t, err, constants.InternalError, false)
	cancel()
	_, err = device.QueryElement(ctx, "emulator-5554", "com.example:id/value")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", err)
	}
}
