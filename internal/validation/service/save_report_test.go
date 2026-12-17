package service_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestSaveReportBackendCompilationParity(t *testing.T) {
	data, err := os.ReadFile("../testdata/save-report-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		SizeCases []struct {
			Name, FieldName, Character string
			Count                      int
			Valid                      bool
		}
		SchemaVersion                       int
		EditorGraph, InputSchema, RuntimeIR json.RawMessage
		Cases                               []struct {
			Name          string
			Valid         bool
			NodeOverrides map[string]map[string]json.RawMessage
			ExtraReport   json.RawMessage
			InputSchema   json.RawMessage
			Validation    struct {
				Status validation.Status
				Errors []struct {
					Code   validation.Code
					NodeID string
					Path   validation.Path
				}
			}
			ExpectedReportNodes           []ir.Node
			ExpectedMinimumRuntimeVersion string
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.SchemaVersion != 1 || len(fixture.Cases) != 16 {
		t.Fatal("incomplete fixture")
	}
	compiler := defaultService(t)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var graph struct {
				SchemaVersion int                          `json:"schemaVersion"`
				EntryNodeID   string                       `json:"entryNodeId"`
				Nodes         []map[string]json.RawMessage `json:"nodes"`
				Edges         []ir.Edge                    `json:"edges"`
			}
			if err := json.Unmarshal(fixture.EditorGraph, &graph); err != nil {
				t.Fatal(err)
			}
			for _, node := range graph.Nodes {
				var id string
				if err := json.Unmarshal(node["id"], &id); err != nil {
					t.Fatal(err)
				}
				for key, value := range tc.NodeOverrides[id] {
					node[key] = value
				}
			}
			if len(tc.ExtraReport) > 0 {
				var extra map[string]json.RawMessage
				if err := json.Unmarshal(tc.ExtraReport, &extra); err != nil {
					t.Fatal(err)
				}
				graph.Nodes = append(graph.Nodes[:3], append([]map[string]json.RawMessage{extra}, graph.Nodes[3:]...)...)
				for i := range graph.Edges {
					if graph.Edges[i].SourceNodeID == "report" {
						graph.Edges[i].TargetNodeID = "report2"
					}
				}
				graph.Edges = append(graph.Edges, ir.Edge{ID: "e4", SourceNodeID: "report2", SourcePort: "success", TargetNodeID: "end"})
			}
			inputSchema := fixture.InputSchema
			if tc.InputSchema != nil {
				inputSchema = tc.InputSchema
			}
			encoded, err := json.Marshal(graph)
			if err != nil {
				t.Fatal(err)
			}
			got, err := compiler.Compile(encoded, inputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if got.Validation.Status != tc.Validation.Status || len(got.Validation.Errors) != len(tc.Validation.Errors) {
				t.Fatalf("%+v", got.Validation)
			}
			for i, want := range tc.Validation.Errors {
				actual := got.Validation.Errors[i]
				if actual.Code != want.Code || actual.NodeID != want.NodeID || !sameJSONPath(actual.Path, want.Path) {
					t.Fatalf("got %+v want %+v", actual, want)
				}
			}
			if !tc.Valid {
				if len(got.RuntimeIR) != 0 {
					t.Fatal("invalid source compiled")
				}
				return
			}
			var doc ir.Document
			if err := json.Unmarshal(got.RuntimeIR, &doc); err != nil {
				t.Fatal(err)
			}
			var reports []ir.Node
			for _, node := range doc.Nodes {
				if node.Type == constants.SaveReportNodeType {
					reports = append(reports, node)
				}
			}
			// Compare JSON meaning: RawMessage whitespace is not compilation semantics.
			actual, _ := json.Marshal(reports)
			want, _ := json.Marshal(tc.ExpectedReportNodes)
			var a, b any
			json.Unmarshal(actual, &a)
			json.Unmarshal(want, &b)
			if !reflect.DeepEqual(a, b) || doc.MinimumRuntimeVersion != tc.ExpectedMinimumRuntimeVersion {
				t.Fatalf("got %s want %s", actual, want)
			}
			columns, err := report.DocumentColumns(t.Context(), &doc)
			if err != nil || len(columns) == 0 {
				t.Fatal(columns, err)
			}
			if tc.Name == "all five sources and integer node output" {
				var a, b any
				json.Unmarshal(got.RuntimeIR, &a)
				json.Unmarshal(fixture.RuntimeIR, &b)
				if !reflect.DeepEqual(a, b) {
					t.Fatal("real compiler differs from full Backend IR")
				}
			}
		})
	}

	for _, tc := range fixture.SizeCases {
		t.Run(tc.Name, func(t *testing.T) {
			var graph map[string]json.RawMessage
			if err := json.Unmarshal(fixture.EditorGraph, &graph); err != nil {
				t.Fatal(err)
			}
			var nodes []map[string]json.RawMessage
			if err := json.Unmarshal(graph["nodes"], &nodes); err != nil {
				t.Fatal(err)
			}
			nodes[2]["config"], _ = json.Marshal(map[string]any{"fields": []report.Field{{Name: tc.FieldName, Type: "string", InputKey: "value1"}}})
			nodes[2]["bindings"], _ = json.Marshal(map[string]any{"value1": map[string]any{"kind": "LITERAL", "value": strings.Repeat(tc.Character, tc.Count)}})
			graph["nodes"], _ = json.Marshal(nodes)
			encoded, err := json.Marshal(graph)
			if err != nil {
				t.Fatal(err)
			}
			got, err := compiler.Compile(encoded, fixture.InputSchema)
			if err != nil || (got.Validation.Status == validation.StatusValid) != tc.Valid {
				t.Fatal(got.Validation, err)
			}
			if !tc.Valid && (len(got.Validation.Errors) != 1 || got.Validation.Errors[0].Code != validation.CodeNodeConfigInvalid || !sameJSONPath(got.Validation.Errors[0].Path, validation.Path{"nodes", 2, "config", "fields"})) {
				t.Fatal(got.Validation)
			}
		})
	}
	// Reuse one service across cases to detect shared-catalog mutation.
	got, err := compiler.Compile(fixture.EditorGraph, fixture.InputSchema)
	if err != nil || got.Validation.Status != validation.StatusValid {
		t.Fatal(got, err)
	}
}
