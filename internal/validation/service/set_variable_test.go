package service_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestVariableOperationsBackendCompilationParity(t *testing.T) {
	data, err := os.ReadFile("../testdata/set-variable-operations-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		EditorGraph, InputSchema, RuntimeIR json.RawMessage
		Cases                               []struct {
			Name                  string
			Valid                 bool
			NodeOverrides         map[string]map[string]json.RawMessage
			DefinitionOverrides   map[string]json.RawMessage
			ExpectedVariableNodes []ir.Node
			Validation            struct {
				Errors []struct {
					Code validation.Code
					Path validation.Path
				}
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != 25 {
		t.Fatal("incomplete Backend fixture")
	}
	compiler := defaultService(t)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var graph map[string]json.RawMessage
			var nodes []map[string]json.RawMessage
			if err := json.Unmarshal(fixture.EditorGraph, &graph); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(graph["nodes"], &nodes); err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				var id string
				json.Unmarshal(node["id"], &id)
				for key, raw := range tc.NodeOverrides[id] {
					node[key] = raw
				}
			}
			graph["nodes"], _ = json.Marshal(nodes)
			encoded, _ := json.Marshal(graph)
			before := bytes.Clone(encoded)
			result, err := compiler.Compile(encoded, fixture.InputSchema)
			if err != nil || !bytes.Equal(before, encoded) {
				t.Fatal(result, err)
			}
			// Local compilation uses the updated installed definition, never the fixture's historical override.
			valid := tc.Valid || len(tc.DefinitionOverrides) != 0
			if (result.Validation.Status == validation.StatusValid) != valid {
				t.Fatal(result.Validation)
			}
			if !valid {
				if len(result.Validation.Errors) != len(tc.Validation.Errors) {
					t.Fatal(result.Validation.Errors)
				}
				for index, expected := range tc.Validation.Errors {
					actual := result.Validation.Errors[index]
					if actual.Code != expected.Code || !sameJSONPath(actual.Path, expected.Path) {
						t.Fatal(actual, expected)
					}
				}
				return
			}
			var doc ir.Document
			if err := json.Unmarshal(result.RuntimeIR, &doc); err != nil {
				t.Fatal(err)
			}
			if doc.MinimumRuntimeVersion != constants.RuntimeIRVariableOperationsMinimumVersion {
				t.Fatal(doc.MinimumRuntimeVersion)
			}
			var actual []ir.Node
			for _, node := range doc.Nodes {
				if node.Type == constants.SetVariableNodeType {
					actual = append(actual, node)
				}
			}
			if tc.Valid {
				a, _ := json.Marshal(actual)
				b, _ := json.Marshal(tc.ExpectedVariableNodes)
				var av, bv any
				json.Unmarshal(a, &av)
				json.Unmarshal(b, &bv)
				if !reflect.DeepEqual(av, bv) {
					t.Fatalf("got %s want %s", a, b)
				}
			}
		})
	}
	compiled, err := compiler.Compile(fixture.EditorGraph, fixture.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	json.Unmarshal(compiled.RuntimeIR, &actual)
	json.Unmarshal(fixture.RuntimeIR, &expected)
	if !reflect.DeepEqual(actual, expected) {
		t.Fatal("full IR differs from Backend")
	}
}

func TestVariableModelBoundsAndRegistryOwnership(t *testing.T) {
	registry, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"name":"x","scope":"FLOW"}`, true},
		{`{"name":"x","scope":"FLOW","operation":null}`, false},
		{`{"name":"x","scope":"FLOW","operation":"BUILD_TEXT","parts":[null]}`, false},
		{`{"name":"x","scope":"FLOW","operation":"BUILD_TEXT","parts":[{"inputKey":"a","extra":true}]}`, false},
		{`{"name":"x","scope":"FLOW","operation":"CONVERT","targetType":"number","parts":[]}`, false},
	} {
		var raw ir.Object
		json.Unmarshal([]byte(tc.raw), &raw)
		config, issues, err := variableoperation.DecodeConfig(t.Context(), raw)
		if err != nil || (config != nil) != tc.valid || (len(issues) == 0) != tc.valid {
			t.Fatal(config, issues, err)
		}
	}
	for _, count := range []int{99, 100, 101} {
		parts := make([]map[string]string, count)
		for index := range parts {
			parts[index] = map[string]string{"inputKey": fmt.Sprintf("part%d", index)}
		}
		encoded, _ := json.Marshal(map[string]any{"name": "text", "scope": "FLOW", "operation": "BUILD_TEXT", "parts": parts})
		var raw ir.Object
		json.Unmarshal(encoded, &raw)
		config, _, err := variableoperation.DecodeConfig(t.Context(), raw)
		if err != nil || (config != nil) != (count <= 100) {
			t.Fatal(count, err)
		}
	}
	for _, steps := range []int{99, 100} {
		rows := make([]map[string]string, steps)
		for index := range rows {
			rows[index] = map[string]string{"operator": "ADD", "inputKey": fmt.Sprintf("operand%d", index)}
		}
		encoded, _ := json.Marshal(map[string]any{"name": "number", "scope": "FLOW", "operation": "CALCULATE", "initialInputKey": "initial", "steps": rows})
		var raw ir.Object
		json.Unmarshal(encoded, &raw)
		config, _, err := variableoperation.DecodeConfig(t.Context(), raw)
		if err != nil || (config != nil) != (steps < 100) {
			t.Fatal(steps, err)
		}
	}
	var assign, calc ir.Object
	json.Unmarshal([]byte(`{"name":"x","scope":"FLOW"}`), &assign)
	json.Unmarshal([]byte(`{"name":"x","scope":"FLOW","operation":"CALCULATE","initialInputKey":"value","steps":[{"operator":"ADD","inputKey":"a"}]}`), &calc)
	field, ok := registry.Input(constants.SetVariableNodeType, calc, "value")
	if !ok || !field.Required || field.Schema.Type != nodecontract.FieldTypeNumber {
		t.Fatal(field)
	}
	field.Schema.BindingKinds["UNSUPPORTED"] = nil
	for _, value := range []string{`"Tiếng Việt 😀"`, `false`, `0`, `1e20`} {
		if !registry.ValidInputValue(constants.SetVariableNodeType, assign, "value", []byte(value)) {
			t.Fatal(value)
		}
	}
	if registry.ValidInputValue(constants.SetVariableNodeType, calc, "value", []byte(`"12"`)) {
		t.Fatal("calculation coerces numeric text")
	}
	field, ok = registry.Input(constants.SetVariableNodeType, assign, "value")
	if !ok || field.Schema.Type != "" || len(field.Sources) != 5 {
		t.Fatal("shared catalog mutated", field)
	}
}
