package adb

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/config"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/processrunner"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestGestureBudgetCheckedAfterToolchainResolution(t *testing.T) {
	for _, test := range []struct {
		name     string
		command  DeviceCommand
		budget   time.Duration
		wantExit bool
	}{
		{"swipe has time", SwipeCommand{DurationMS: 300}, 501 * time.Millisecond, true},
		{"swipe equals remaining budget", SwipeCommand{DurationMS: 300}, 500 * time.Millisecond, false},
		{"swipe exceeds remaining budget", SwipeCommand{DurationMS: 300}, 450 * time.Millisecond, false},
		{"long press has time", LongPressCommand{DurationMS: 800}, 1001 * time.Millisecond, true},
		{"long press equals remaining budget", LongPressCommand{DurationMS: 800}, time.Second, false},
		{"long press exceeds remaining budget", LongPressCommand{DurationMS: 800}, 950 * time.Millisecond, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), executableName())
			if err := os.WriteFile(binary, nil, 0700); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				resolver := NewResolver(config.ADBConfig{ExecutablePath: binary})
				versionCalls, gestures := 0, 0
				resolver.run = func(_ context.Context, _ string, args []string, _ time.Duration) processrunner.Result {
					code := 0
					if reflect.DeepEqual(args, []string{"version"}) {
						versionCalls++
						time.Sleep(200 * time.Millisecond)
						return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &code, Stdout: []byte("Android Debug Bridge version 1.0.41\n")}
					}
					gestures++
					return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &code}
				}
				ctx, cancel := context.WithTimeout(t.Context(), test.budget)
				defer cancel()
				err := NewDispatcher(resolver).Dispatch(ctx, "emulator-5554", test.command)
				if versionCalls != 1 {
					t.Fatalf("version probes = %d, want 1", versionCalls)
				}
				if test.wantExit {
					if err != nil || gestures != 1 {
						t.Fatalf("error = %v, gestures = %d, want one successful gesture", err, gestures)
					}
				} else if !errors.Is(err, context.DeadlineExceeded) || gestures != 0 {
					t.Fatalf("error = %v, gestures = %d, want deadline failure before dispatch", err, gestures)
				}
			})
		})
	}
}

func TestDispatchRejectsInvalidGesturesBeforeResolving(t *testing.T) {
	resolver := NewResolver(config.ADBConfig{})
	resolver.executable = func() (string, error) {
		t.Fatal("invalid command reached ADB resolution")
		return "", nil
	}
	dispatcher := NewDispatcher(resolver)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, command := range []DeviceCommand{
		SwipeCommand{DurationMS: 0},
		SwipeCommand{DurationMS: constants.MaxAndroidSwipeDurationMS + 1},
		SwipeCommand{EndX: -1, DurationMS: 1},
		LongPressCommand{DurationMS: 0},
		LongPressCommand{DurationMS: constants.MaxAndroidLongPressDurationMS + 1},
		LongPressCommand{Y: -1, DurationMS: 1},
	} {
		assertCommandError(t, dispatcher.Dispatch(ctx, "emulator-5554", command), constants.CommandInputUnsupported, false)
	}
}

func TestDispatchBindsExactSerial(t *testing.T) {
	resolver := NewResolver(config.ADBConfig{})
	resolver.verified.Executable = "verified executable"
	var calls [][]string
	resolver.run = func(ctx context.Context, executable string, args []string, budget time.Duration) processrunner.Result {
		deadline, _ := ctx.Deadline()
		if executable != resolver.verified.Executable || budget <= 0 || budget > time.Second || deadline.IsZero() {
			t.Fatalf("unexpected invocation: %q, budget %v, deadline %v", executable, budget, deadline)
		}
		calls = append(calls, args)
		exitCode := 0
		return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &exitCode}
	}
	dispatcher := NewDispatcher(resolver)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, serial := range []string{"emulator-5554", "[2001:db8::1]:5555"} {
		if err := dispatcher.Dispatch(ctx, serial, TapCommand{X: 0, Y: constants.MaxAndroidPixelCoordinate}); err != nil {
			t.Fatal(err)
		}
	}
	if err := dispatcher.Dispatch(ctx, "[2001:db8::1]:5555", LongPressCommand{X: 120, Y: 300, DurationMS: 800}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.Dispatch(ctx, "emulator-5554", PressBackCommand{}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.Dispatch(ctx, "[2001:db8::1]:5555", PressHomeCommand{}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"-s", "emulator-5554", "shell", "-T", "input", "tap", "0", "100000"},
		{"-s", "[2001:db8::1]:5555", "shell", "-T", "input", "tap", "0", "100000"},
		{"-s", "[2001:db8::1]:5555", "shell", "-T", "input", "swipe", "120", "300", "120", "300", "800"},
		{"-s", "emulator-5554", "shell", "-T", "input", "keyevent", "KEYCODE_BACK"},
		{"-s", "[2001:db8::1]:5555", "shell", "-T", "input", "keyevent", "KEYCODE_HOME"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for _, tc := range []struct {
		name, text, selected, broadcast, code string
		cancelAfterProbe                      bool
	}{
		{name: "Vietnamese", text: "Sơn Tùng MTP", selected: constants.AndroidUnicodeIME, broadcast: constants.AndroidBroadcastSuccess},
		{name: "combining and emoji", text: "So\u031bn Tu\u0300ng 👋", selected: constants.AndroidUnicodeIMEFull, broadcast: constants.AndroidBroadcastSuccess},
		{name: "missing helper", text: "Sơn Tùng MTP", selected: "null", code: constants.CommandInputUnsupported},
		{name: "other keyboard", text: "Sơn Tùng MTP", selected: "com.example.keyboard/.IME", code: constants.CommandInputUnsupported},
		{name: "unconfirmed broadcast", text: "Sơn Tùng MTP", selected: constants.AndroidUnicodeIME, code: constants.CommandFailed},
		{name: "cancel after probe", text: "Sơn Tùng MTP", selected: constants.AndroidUnicodeIME, cancelAfterProbe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var calls [][]string
			resolver.run = func(_ context.Context, _ string, args []string, _ time.Duration) processrunner.Result {
				calls = append(calls, args)
				stdout := tc.broadcast
				if len(calls) == 1 {
					stdout = tc.selected + "\n"
					if tc.cancelAfterProbe {
						cancel()
					}
				}
				exitCode := 0
				return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &exitCode, Stdout: []byte(stdout)}
			}
			err := dispatcher.Dispatch(ctx, "emulator-5554", InputTextCommand{Text: tc.text})
			if tc.cancelAfterProbe {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want cancellation", err)
				}
			} else if tc.code != "" {
				assertCommandError(t, err, tc.code, false)
				if strings.Contains(err.Error(), tc.text) || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(tc.text))) {
					t.Fatal("error disclosed input text")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := [][]string{{"-s", "emulator-5554", "shell", "-T", "settings", "--user", "current", "get", "secure", "default_input_method"}}
			if !tc.cancelAfterProbe && (tc.selected == constants.AndroidUnicodeIME || tc.selected == constants.AndroidUnicodeIMEFull) {
				want = append(want, []string{"-s", "emulator-5554", "shell", "-T", "am", "broadcast", "--user", "current",
					"-p", constants.AndroidUnicodeIMEPackage, "-a", constants.AndroidUnicodeIMEAction,
					"--es", "msg", base64.StdEncoding.EncodeToString([]byte(tc.text))})
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("calls = %v, want %v", calls, want)
			}
		})
	}
}

type unknownCommand struct{}

func (unknownCommand) deviceCommand() {}

func TestDispatchRejectsBeforeRunningADB(t *testing.T) {
	resolver := NewResolver(config.ADBConfig{})
	resolver.executable = func() (string, error) {
		t.Fatal("invalid request started ADB resolution")
		return "", nil
	}
	dispatcher := NewDispatcher(resolver)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	for _, test := range []struct {
		name    string
		ctx     context.Context
		serial  string
		command DeviceCommand
		code    string
	}{
		{"no deadline", context.Background(), "emulator-5554", TapCommand{}, constants.InternalError},
		{"invalid serial", ctx, "emulator 5554", TapCommand{}, constants.InternalError},
		{"missing command", ctx, "emulator-5554", nil, constants.InternalError},
		{"unknown command", ctx, "emulator-5554", unknownCommand{}, constants.InternalError},
		{"negative pixel", ctx, "emulator-5554", TapCommand{X: -1}, constants.CommandInputUnsupported},
		{"pixel above limit", ctx, "emulator-5554", TapCommand{Y: constants.MaxAndroidPixelCoordinate + 1}, constants.CommandInputUnsupported},
		{"unsupported input text", ctx, "emulator-5554", InputTextCommand{Text: "%s"}, constants.CommandInputUnsupported},
		{"invalid UTF-8 text", ctx, "emulator-5554", InputTextCommand{Text: string([]byte{0xff})}, constants.CommandInputUnsupported},
		{"empty input text without deadline", t.Context(), "emulator-5554", InputTextCommand{}, constants.InternalError},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCommandError(t, dispatcher.Dispatch(test.ctx, test.serial, test.command), test.code, false)
		})
	}
	if err := dispatcher.Dispatch(ctx, "emulator-5554", InputTextCommand{}); err != nil {
		t.Fatalf("empty input text should complete without ADB: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := dispatcher.Dispatch(cancelled, "emulator-5554", TapCommand{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
	expired, expire := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer expire()
	if err := dispatcher.Dispatch(expired, "emulator-5554", TapCommand{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
}

func TestDispatchResolverFailureAndCancellation(t *testing.T) {
	for _, cancelDuringResolve := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		resolver := NewResolver(config.ADBConfig{})
		resolver.executable = func() (string, error) {
			if cancelDuringResolve {
				cancel()
			}
			return "", os.ErrNotExist
		}
		resolver.run = func(context.Context, string, []string, time.Duration) processrunner.Result {
			t.Fatal("action started after unsuccessful resolution")
			return processrunner.Result{}
		}
		err := NewDispatcher(resolver).Dispatch(ctx, "emulator-5554", TapCommand{})
		cancel()
		if !cancelDuringResolve {
			assertCommandError(t, err, constants.ADBUnavailable, true)
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want cancellation", err)
		}
	}
}

func TestDispatchClassifiesActionOutcomeWithoutRetry(t *testing.T) {
	for _, test := range []struct {
		name      string
		outcome   processrunner.Outcome
		code      string
		retryable bool
		context   error
	}{
		{"start failed", processrunner.StartFailed, constants.CommandStartFailed, true, nil},
		{"invalid invocation", processrunner.InvalidRequest, constants.InternalError, false, nil},
		{"host command line too long", processrunner.CommandLineTooLong, constants.CommandInputUnsupported, false, nil},
		{"nonzero exit", processrunner.NonzeroExit, constants.CommandFailed, false, nil},
		{"ambiguous failure", processrunner.RunnerFailed, constants.CommandFailed, false, nil},
		{"success without exit code", processrunner.Succeeded, constants.CommandFailed, false, nil},
		{"timeout", processrunner.TimedOut, "", false, context.DeadlineExceeded},
		{"cancelled", processrunner.Cancelled, "", false, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolver := NewResolver(config.ADBConfig{})
			resolver.verified.Executable = "verified executable"
			calls, observations := 0, 0
			resolver.run = func(_ context.Context, _ string, args []string, _ time.Duration) processrunner.Result {
				if reflect.DeepEqual(args, []string{"devices", "-l"}) {
					observations++
				} else {
					calls++
				}
				return processrunner.Result{Outcome: test.outcome, Stderr: []byte("private diagnostics")}
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := NewDispatcher(resolver).Dispatch(ctx, "emulator-5554", TapCommand{})
			if test.context == nil {
				assertCommandError(t, err, test.code, test.retryable)
				if strings.Contains(err.Error(), "private diagnostics") {
					t.Fatal("error exposed process diagnostics")
				}
			} else if !errors.Is(err, test.context) {
				t.Fatalf("error = %v, want %v", err, test.context)
			}
			if calls != 1 {
				t.Fatalf("action calls = %d, want 1", calls)
			}
			wantObservations := 0
			if test.outcome == processrunner.NonzeroExit {
				wantObservations = 1
			}
			if observations != wantObservations {
				t.Fatalf("transport observations = %d, want %d", observations, wantObservations)
			}
		})
	}
}

func assertCommandError(t *testing.T, err error, code string, retryable bool) {
	t.Helper()
	var failure xerror.CommandError
	if !errors.As(err, &failure) || failure.Code != code || failure.Retryable != retryable {
		t.Fatalf("error = %#v, want %s with retryable=%t", err, code, retryable)
	}
}

func TestTransportObservationMappingAndContextPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, listing, code string
		observationFails    bool
		cancel              bool
		deadline            bool
	}{
		{name: "missing", code: constants.DeviceDisconnected},
		{name: "connected keeps original", listing: "emulator-5554\tdevice\n", code: constants.CommandFailed},
		{name: "offline", listing: "emulator-5554\toffline\n", code: constants.DeviceOffline},
		{name: "unauthorized", listing: "emulator-5554\tunauthorized\n", code: constants.DeviceUnauthorized},
		{name: "failed diagnostic cannot prove loss", observationFails: true, code: constants.CommandFailed},
		{name: "cancel during diagnostic", cancel: true},
		{name: "deadline during diagnostic", deadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := time.Second
			if tc.deadline {
				budget = 50 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			resolver := NewResolver(config.ADBConfig{})
			resolver.verified.Executable = "verified executable"
			actions, observations := 0, 0
			resolver.run = func(_ context.Context, _ string, args []string, _ time.Duration) processrunner.Result {
				zero, one := 0, 1
				if reflect.DeepEqual(args, []string{"devices", "-l"}) {
					observations++
					if tc.cancel {
						cancel()
					}
					if tc.deadline {
						<-ctx.Done()
					}
					if tc.observationFails {
						return processrunner.Result{Outcome: processrunner.NonzeroExit, ExitCode: &one}
					}
					return processrunner.Result{Outcome: processrunner.Succeeded, ExitCode: &zero,
						Stdout: []byte("List of devices attached\n" + tc.listing)}
				}
				actions++
				return processrunner.Result{Outcome: processrunner.NonzeroExit, ExitCode: &one}
			}
			err := NewDispatcher(resolver).Dispatch(ctx, "emulator-5554", PressHomeCommand{})
			if tc.cancel || tc.deadline {
				want := context.Canceled
				if tc.deadline {
					want = context.DeadlineExceeded
				}
				if !errors.Is(err, want) {
					t.Fatal("diagnostic replaced owner cancellation/deadline", err)
				}
			} else {
				assertCommandError(t, err, tc.code, false)
			}
			if actions != 1 || observations != 1 {
				t.Fatal("transport diagnosis repeated the action", actions, observations)
			}
		})
	}
}
