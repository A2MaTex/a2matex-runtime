package setvariable

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestEvaluateBackendVectors(t *testing.T) {
	data, err := os.ReadFile("../../validation/testdata/set-variable-operations-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		ResolvedCases []struct {
			Name           string
			Config, Inputs ir.Object
			ExpectedValue  json.RawMessage
			ExpectedError  string
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.ResolvedCases) != 18 {
		t.Fatal("incomplete Backend fixture")
	}
	for _, tc := range fixture.ResolvedCases {
		t.Run(tc.Name, func(t *testing.T) {
			config, issues, err := variableoperation.DecodeConfig(t.Context(), tc.Config)
			if err != nil || config == nil || len(issues) != 0 {
				t.Fatal(issues, err)
			}
			before, _ := json.Marshal(tc.Inputs)
			got, err := Evaluate(t.Context(), config, tc.Inputs)
			if tc.ExpectedError != "" {
				var operation *xerror.OperationError
				var command xerror.CommandError
				if got != nil || !errors.As(err, &operation) || operation.Detail != tc.ExpectedError ||
					!errors.As(err, &command) || command.Code != constants.CommandInputUnsupported || command.Retryable {
					t.Fatal(got, err)
				}
			} else {
				var actual, expected any
				if err != nil || json.Unmarshal(got, &actual) != nil || json.Unmarshal(tc.ExpectedValue, &expected) != nil || !reflect.DeepEqual(actual, expected) {
					t.Fatalf("got %s want %s: %v", got, tc.ExpectedValue, err)
				}
			}
			after, _ := json.Marshal(tc.Inputs)
			if !bytes.Equal(before, after) {
				t.Fatal("evaluation mutated inputs")
			}
		})
	}
}

func TestEvaluateLimitsOwnershipAndFailures(t *testing.T) {
	decode := func(raw string) *variableoperation.Config {
		t.Helper()
		var object ir.Object
		if err := json.Unmarshal([]byte(raw), &object); err != nil {
			t.Fatal(err)
		}
		config, issues, err := variableoperation.DecodeConfig(t.Context(), object)
		if err != nil || len(issues) != 0 {
			t.Fatal(issues, err)
		}
		return config
	}
	text := decode(`{"name":"message","scope":"FLOW","operation":"BUILD_TEXT","parts":[{"inputKey":"a"},{"inputKey":"b"}]}`)
	assign := decode(`{"name":"message","scope":"FLOW"}`)
	calc := decode(`{"name":"iteration","scope":"FLOW","operation":"CALCULATE","initialInputKey":"initial","steps":[{"operator":"ADD","inputKey":"increment"}]}`)
	result, err := Evaluate(t.Context(), calc, ir.Object{"initial": []byte(`1`), "increment": []byte(`1`)})
	if err != nil || string(result) != "2" {
		t.Fatal(string(result), err)
	}
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"at encoded limit", strings.Repeat("a", constants.MaxVariableValueBytes-2), true},
		{"over encoded limit", strings.Repeat("a", constants.MaxVariableValueBytes-1), false},
		{"Go escaping grows", strings.Repeat("<", constants.MaxVariableValueBytes/6+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.raw)
			got, err := Evaluate(t.Context(), text, ir.Object{"a": raw, "b": []byte(`""`)})
			if (err == nil) != tc.valid || (!tc.valid && got != nil) {
				t.Fatal(len(got), err)
			}
		})
	}
	inputs := ir.Object{"value": []byte(`"private-sentinel"`)}
	part, _ := json.Marshal(strings.Repeat("a", constants.MaxVariableValueBytes/2))
	if got, err := Evaluate(t.Context(), text, ir.Object{"a": part, "b": part}); got != nil || err == nil {
		t.Fatal("joined values exceeded the encoded budget", len(got), err)
	}
	unescaped := []byte(`"` + strings.Repeat("<", constants.MaxVariableValueBytes/6+1) + `"`)
	if got, err := Evaluate(t.Context(), assign, ir.Object{"value": unescaped}); got != nil || err == nil {
		t.Fatal("final JSON escaping exceeded the encoded budget", len(got), err)
	}
	owned, err := Evaluate(t.Context(), assign, inputs)
	if err != nil {
		t.Fatal(err)
	}
	inputs["value"][1] = 'x'
	if string(owned) != `"private-sentinel"` {
		t.Fatal("candidate aliases inputs")
	}
	for _, raw := range []string{`null`, `[]`, `{}`, `"\ud800"`, `1e999`} {
		if got, err := Evaluate(t.Context(), assign, ir.Object{"value": []byte(raw)}); err == nil || got != nil {
			t.Fatal(raw, err)
		}
	}
	if got, err := Evaluate(t.Context(), calc, ir.Object{"initial": []byte(`1`), "wrong": []byte(`2`)}); err == nil || got != nil {
		t.Fatal(got, err)
	}
	calc.Steps[0].InputKey = "initial"
	if got, err := Evaluate(t.Context(), calc, ir.Object{}); err == nil || got != nil {
		t.Fatal("mutated config accepted")
	}
	if got, err := Evaluate(t.Context(), nil, nil); err == nil || got != nil {
		t.Fatal("nil config accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := Evaluate(ctx, assign, inputs); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	for _, tc := range []struct {
		target   string
		value    any
		expected string
	}{
		{"string", math.Copysign(0, -1), `"0"`},
		{"number", "+.5", `0.5`},
		{"number", "1.", `1`},
		{"boolean", "\tFaLsE\r", `false`},
	} {
		config := decode(fmt.Sprintf(`{"name":"converted","scope":"FLOW","operation":"CONVERT","targetType":%q}`, tc.target))
		raw, _ := json.Marshal(tc.value)
		got, err := Evaluate(t.Context(), config, ir.Object{"value": raw})
		if err != nil || string(got) != tc.expected {
			t.Fatal(string(got), err)
		}
	}
	bad := decode(`{"name":"converted","scope":"FLOW","operation":"CONVERT","targetType":"number"}`)
	_, err = Evaluate(t.Context(), bad, ir.Object{"value": []byte(`"private-sentinel"`)})
	if err == nil || strings.Contains(err.Error(), "private-sentinel") {
		t.Fatal(err)
	}
}

func TestPrepareExactContractAndOwnedScalar(t *testing.T) {
	for _, tc := range []struct {
		name, config, inputs string
		valid                bool
	}{
		{"number", `{"name":"score","scope":"FLOW"}`, `{"value": 10.0 }`, true},
		{"false", `{"name":"score","scope":"RUN_GROUP"}`, `{"value":false}`, true},
		{"empty", `{"name":"score","scope":"FLOW"}`, `{"value":""}`, true},
		{"zero", `{"name":"score","scope":"FLOW"}`, `{"value":0}`, true},
		{"missing scope", `{"name":"score"}`, `{"value":1}`, false},
		{"wrong scope", `{"name":"score","scope":"GLOBAL"}`, `{"value":1}`, false},
		{"invalid name", `{"name":"private bad name","scope":"FLOW"}`, `{"value":1}`, false},
		{"extra config", `{"name":"score","scope":"FLOW","extra":1}`, `{"value":1}`, false},
		{"extra input", `{"name":"score","scope":"FLOW"}`, `{"value":1,"extra":1}`, false},
		{"wrong input", `{"name":"score","scope":"FLOW"}`, `{"other":1}`, false},
		{"null", `{"name":"score","scope":"FLOW"}`, `{"value":null}`, false},
		{"array", `{"name":"score","scope":"FLOW"}`, `{"value":[]}`, false},
		{"object", `{"name":"score","scope":"FLOW"}`, `{"value":{}}`, false},
		{"nonfinite", `{"name":"score","scope":"FLOW"}`, `{"value":1e999}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config, inputs ir.Object
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.inputs), &inputs); err != nil {
				t.Fatal(err)
			}
			got, err := Prepare(t.Context(), config, inputs)
			if tc.valid {
				if err != nil || len(got.Value) == 0 || got.RunGroupID != "" {
					t.Fatal(got, err)
				}
				before := string(got.Value)
				inputs["value"][0] = 'x'
				if string(got.Value) != before {
					t.Fatal("candidate aliases input")
				}
			} else {
				var command xerror.CommandError
				if !errors.As(err, &command) || command.Code != constants.CommandInputUnsupported || command.Retryable || strings.Contains(err.Error(), "private") {
					t.Fatal(got, err)
				}
			}
		})
	}
}

func TestInvokeRequiresLiveAttemptAndReturnsEmptyOutput(t *testing.T) {
	call := registry.Invocation{StageVariable: func(context.Context, json.RawMessage) error { return nil }, Config: ir.Object{"name": []byte(`"score"`), "scope": []byte(`"FLOW"`)}, Inputs: ir.Object{"value": []byte(`true`)}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := Invoke(ctx, call)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	cancel()
	if _, err := Invoke(ctx, call); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Invoke(t.Context(), call); err == nil {
		t.Fatal("unbounded attempt accepted")
	}
}

func TestPrepareScalarSizeLimit(t *testing.T) {
	config := ir.Object{"name": []byte(`"score"`), "scope": []byte(`"FLOW"`)}
	for _, size := range []int{constants.MaxVariableValueBytes, constants.MaxVariableValueBytes + 1} {
		value := []byte(`"` + strings.Repeat("a", size-2) + `"`)
		got, err := Prepare(t.Context(), config, ir.Object{"value": value})
		if size == constants.MaxVariableValueBytes {
			if err != nil || len(got.Value) != size {
				t.Fatal(len(got.Value), err)
			}
		} else if err == nil {
			t.Fatal("oversized scalar accepted")
		}
	}
}
