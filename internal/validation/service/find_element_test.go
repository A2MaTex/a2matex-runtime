package service_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	handlerregistry "github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/runtimeir"
)

func TestFindElementBackendParity(t *testing.T) {
	data, err := os.ReadFile("../testdata/find-element-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Graphs, RuntimeIR map[string]json.RawMessage
		InputSchema       json.RawMessage
		Cases             []struct {
			ID, Graph string
			Patches   []struct {
				Path   []any
				Value  json.RawMessage
				Remove bool
			}
			ExpectedDiagnostics []struct {
				Code validation.Code
				Path validation.Path
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			var graph any
			if err := json.Unmarshal(fixture.Graphs[tc.Graph], &graph); err != nil {
				t.Fatal(err)
			}
			for _, patch := range tc.Patches {
				patchFindGraph(graph, patch.Path, patch.Value, patch.Remove)
			}
			raw, _ := json.Marshal(graph)
			got, err := defaultService(t).Compile(raw, fixture.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
				t.Fatalf("%+v", got.Validation)
			}
			for i, want := range tc.ExpectedDiagnostics {
				if got.Validation.Errors[i].Code != want.Code || !sameJSONPath(got.Validation.Errors[i].Path, want.Path) {
					t.Fatalf("%+v", got.Validation)
				}
			}
			if len(tc.ExpectedDiagnostics) > 0 {
				if len(got.RuntimeIR) > 0 {
					t.Fatal("invalid graph compiled")
				}
				return
			}
			var want map[string]any
			json.Unmarshal(fixture.RuntimeIR[tc.Graph], &want)
			// Apply contract-authored binding/config patches to expected IR as documented by the fixture.
			for _, patch := range tc.Patches {
				path := append([]any(nil), patch.Path...)
				for i, part := range path {
					if part == "bindings" {
						path[i] = "inputs"
					}
				}
				var value any
				if err := json.Unmarshal(patch.Value, &value); err != nil && !patch.Remove {
					t.Fatal(err)
				}
				if binding, ok := value.(map[string]any); ok && binding["kind"] != nil {
					copy := make(map[string]any)
					for k, v := range binding {
						if k == "kind" {
							k = "source"
						}
						copy[k] = v
					}
					value = copy
				}
				patchFindGraph(want, path, value, patch.Remove)
			}
			var actual any
			json.Unmarshal(got.RuntimeIR, &actual)
			if got.Validation.Status != validation.StatusValid || !reflect.DeepEqual(actual, want) {
				t.Fatalf("%+v\ngot %s\nwant %+v", got.Validation, got.RuntimeIR, want)
			}
		})
	}
	data, err = os.ReadFile("../../../examples/t29/compile-workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct{ EditorGraph, InputSchema json.RawMessage }
	json.Unmarshal(data, &example)
	if got, err := defaultService(t).Compile(example.EditorGraph, example.InputSchema); err != nil || got.Validation.Status != validation.StatusValid {
		t.Fatal(got, err)
	}
}

func patchFindGraph(value any, path []any, replacement any, remove bool) {
	for _, key := range path[:len(path)-1] {
		switch current := value.(type) {
		case map[string]any:
			value = current[key.(string)]
		case []any:
			value = current[int(key.(float64))]
		}
	}
	last := path[len(path)-1]
	switch current := value.(type) {
	case map[string]any:
		if remove {
			delete(current, last.(string))
		} else {
			current[last.(string)] = replacement
		}
	case []any:
		current[int(last.(float64))] = replacement
	}
}

func TestFindAdmissionVersionAndRuntimeInfoInventory(t *testing.T) {
	data, err := os.ReadFile("../../../examples/t29/compile-workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct{ EditorGraph, InputSchema json.RawMessage }
	json.Unmarshal(data, &example)
	compiled, err := defaultService(t).Compile(example.EditorGraph, example.InputSchema)
	if err != nil || compiled.Validation.Status != validation.StatusValid {
		t.Fatal(compiled, err)
	}
	catalog, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var registrations []handlerregistry.Registration
	for _, kind := range []string{"flow.start", "android.find_element", "android.tap", "flow.end"} {
		registrations = append(registrations, handlerregistry.Registration{Type: kind, RuntimeHandler: kind, Run: func(context.Context, handlerregistry.Invocation) (map[string]any, error) {
			t.Fatal("admission performed IO")
			return nil, nil
		}})
	}
	handlers, err := handlerregistry.New(catalog, registrations)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"0.3.0", "0.4.0"} {
		validator, err := runtimeir.New(catalog, handlers, version)
		if err != nil {
			t.Fatal(err)
		}
		checked, err := validator.Validate(t.Context(), compiled.RuntimeIR, []json.RawMessage{json.RawMessage(`{"productTitle":"Coupon A","containerResourceId":"example:id/list"}`)})
		if err != nil || (checked.Validation.Status == validation.StatusValid) != (version == "0.4.0") {
			t.Fatal(version, checked.Validation, err)
		}
	}
}
