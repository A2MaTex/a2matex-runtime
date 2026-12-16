package service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	handlerregistry "github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/runtimeir"
)

func TestCallAPIBackendParity(t *testing.T) {
	raw, err := os.ReadFile("../testdata/call-api-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Definition              json.RawMessage
		CanonicalDefinitionHash string
		EditorGraph             json.RawMessage
		InputSchema             json.RawMessage
		Cases                   []struct {
			ID      string
			Patches []struct {
				Path  []any
				Value any
			}
			ExpectedDiagnostics []struct {
				Code validation.Code
				Path validation.Path
			}
			Expected *struct {
				MinimumRuntimeVersion  string
				RequiredCapabilities   []string
				NetworkRequirements    json.RawMessage
				Inputs                 json.RawMessage
				CanonicalRuntimeIRHash string
			}
		}
		RequirementsTamperCases []struct {
			ID     string
			Remove bool
			Value  any
		}
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	hash := func(raw []byte) string {
		var obj any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(obj); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
		return hex.EncodeToString(sum[:])
	}
	if hash(f.Definition) != f.CanonicalDefinitionHash {
		t.Fatal("definition fixture hash mismatch")
	}
	catalog, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	entries := []handlerregistry.Registration{}
	for _, kind := range []string{"flow.start", "flow.end", "android.screenshot"} {
		entries = append(entries, handlerregistry.Registration{Type: kind, RuntimeHandler: kind, Run: func(context.Context, handlerregistry.Invocation) (map[string]any, error) {
			t.Fatal("unexpected dispatch")
			return nil, nil
		}})
	}
	handlers, err := handlerregistry.New(catalog, entries)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := runtimeir.New(catalog, handlers, "0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	compiler := defaultService(t)
	for _, tc := range f.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			var graph any
			_ = json.Unmarshal(f.EditorGraph, &graph)
			for _, patch := range tc.Patches {
				graph = patchCallGraph(graph, patch.Path, patch.Value)
			}
			source, _ := json.Marshal(graph)
			got, err := compiler.Compile(source, f.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
				t.Fatalf("diagnostics: %+v", got.Validation.Errors)
			}
			for i, want := range tc.ExpectedDiagnostics {
				if got.Validation.Errors[i].Code != want.Code || !sameJSONPath(got.Validation.Errors[i].Path, want.Path) {
					t.Fatalf("diagnostics: %+v", got.Validation.Errors)
				}
			}
			if tc.Expected == nil {
				if len(got.RuntimeIR) != 0 {
					t.Fatal("invalid graph compiled")
				}
				return
			}
			if got.Validation.Status != validation.StatusValid {
				t.Fatal(got.Validation)
			}
			if gotHash := hash(got.RuntimeIR); gotHash != tc.Expected.CanonicalRuntimeIRHash {
				t.Fatalf("IR hash %s != %s\n%s", gotHash, tc.Expected.CanonicalRuntimeIRHash, got.RuntimeIR)
			}
			var d ir.Document
			_ = json.Unmarshal(got.RuntimeIR, &d)
			if d.MinimumRuntimeVersion != tc.Expected.MinimumRuntimeVersion || !reflect.DeepEqual(d.RequiredCapabilities, tc.Expected.RequiredCapabilities) {
				t.Fatal("version/capability mismatch")
			}
			for _, n := range d.Nodes {
				if n.Type == "network.http.request" && tc.Expected.Inputs != nil {
					actual, _ := json.Marshal(n.Inputs)
					if hash(actual) != hash(tc.Expected.Inputs) {
						t.Fatal("compiled inputs mismatch")
					}
					break
				}
			}
			checked, err := admission.Validate(t.Context(), got.RuntimeIR, []json.RawMessage{json.RawMessage(`{"quantity":2,"deviceName":"máy 📷","apiToken":"test-only"}`)})
			if err != nil {
				t.Fatal(err)
			}
			if d.NetworkRequirements != nil {
				if checked.FailureCode != "RUNTIME_INCOMPATIBLE" {
					t.Fatal(checked.Validation)
				}
				found := false
				for _, e := range checked.Validation.Errors {
					if e.Code == validation.CodeNodeRuntimeHandlerUnavailable {
						found = true
					}
				}
				if !found {
					t.Fatal(checked.Validation)
				}
				for _, tamper := range f.RequirementsTamperCases {
					if tc.ID != "json-five-sources" {
						continue
					}
					var object map[string]any
					_ = json.Unmarshal(got.RuntimeIR, &object)
					if tamper.Remove {
						delete(object, "networkRequirements")
					} else {
						object["networkRequirements"] = tamper.Value
					}
					bad, _ := json.Marshal(object)
					r, err := admission.Validate(t.Context(), bad, []json.RawMessage{json.RawMessage(`{"quantity":2,"deviceName":"test","apiToken":"test"}`)})
					if err != nil || r.FailureCode != "VALIDATION_FAILED" {
						t.Fatal(tamper.ID, r, err)
					}
				}
			} else if checked.Validation.Status != validation.StatusValid {
				t.Fatal(checked.Validation)
			}
		})
	}
}

func patchCallGraph(value any, path []any, replacement any) any {
	if len(path) == 0 {
		return replacement
	}
	switch obj := value.(type) {
	case map[string]any:
		key := path[0].(string)
		obj[key] = patchCallGraph(obj[key], path[1:], replacement)
		return obj
	case []any:
		i := int(path[0].(float64))
		if i == len(obj) {
			obj = append(obj, nil)
		}
		obj[i] = patchCallGraph(obj[i], path[1:], replacement)
		return obj
	default:
		panic("invalid fixture path")
	}
}
