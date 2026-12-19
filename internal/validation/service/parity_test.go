package service_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/editorgraph"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/topology"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

const backendReferenceCommit = "f7e6ef8b89c8d1b5a70e1d921fdae022b8aa75e8"

func TestPublisherMessageBackendParity(t *testing.T) {
	for _, name := range []string{"compile-messages", "compile-failure", "compile-loop-messages"} {
		t.Run("editable-example/"+name, func(t *testing.T) {
			data, err := os.ReadFile("../../../examples/t22/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var input struct{ EditorGraph, InputSchema json.RawMessage }
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatal(err)
			}
			result, err := defaultService(t).Compile(input.EditorGraph, input.InputSchema)
			if err != nil || result.Validation.Status != validation.StatusValid {
				t.Fatal(result, err)
			}
		})
	}
	data, err := os.ReadFile("../testdata/publisher-message-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Graphs      map[string]map[string]json.RawMessage
		InputSchema json.RawMessage
		Cases       []struct {
			Name, Graph, NodeID, DefinitionMinimumVersion, ExpectedMinimumRuntimeVersion string
			Messages, ExpectedMessages, PostDelayMS                                      json.RawMessage
			ExpectedDiagnostics                                                          []struct {
				Code validation.Code
				Path validation.Path
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	compiler := defaultService(t)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.DefinitionMinimumVersion != "" {
				policy, issues := ir.DecodeNodeMessages(tc.Messages)
				if len(issues) != 0 || (ir.Node{Messages: policy}).MinimumRuntimeVersion(tc.DefinitionMinimumVersion) != tc.ExpectedMinimumRuntimeVersion {
					t.Fatal("message lowered definition floor")
				}
				return
			}
			graph := make(map[string]json.RawMessage)
			for key, value := range fixture.Graphs[tc.Graph] {
				graph[key] = value
			}
			var nodes []map[string]json.RawMessage
			if err := json.Unmarshal(graph["nodes"], &nodes); err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if string(node["id"]) == strconv.Quote(tc.NodeID) {
					if tc.Messages != nil {
						node["messages"] = tc.Messages
					}
					if tc.PostDelayMS != nil {
						node["postDelayMs"] = tc.PostDelayMS
					}
				}
			}
			graph["nodes"], _ = json.Marshal(nodes)
			raw, _ := json.Marshal(graph)
			got, err := compiler.Compile(raw, fixture.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.ExpectedDiagnostics) != 0 {
				if got.Validation.Status != validation.StatusInvalid || len(got.RuntimeIR) != 0 || len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
					t.Fatal(got)
				}
				for i, want := range tc.ExpectedDiagnostics {
					a, _ := json.Marshal(got.Validation.Errors[i].Path)
					b, _ := json.Marshal(want.Path)
					if got.Validation.Errors[i].Code != want.Code || !bytes.Equal(a, b) {
						t.Fatal(got.Validation)
					}
				}
				return
			}
			var document ir.Document
			if got.Validation.Status != validation.StatusValid || json.Unmarshal(got.RuntimeIR, &document) != nil || document.MinimumRuntimeVersion != tc.ExpectedMinimumRuntimeVersion {
				t.Fatal(got)
			}
			for _, node := range document.Nodes {
				if node.ID != tc.NodeID {
					continue
				}
				var expected *ir.NodeMessages
				if tc.ExpectedMessages != nil {
					json.Unmarshal(tc.ExpectedMessages, &expected)
				}
				if !reflect.DeepEqual(node.Messages, expected) {
					t.Fatal(node.Messages, expected)
				}
			}
		})
	}
}

func TestPostDelayBackendParity(t *testing.T) {
	// Exact T12 fixture from Backend 7ef3e84; its digest also seals any local source changes.
	data, err := os.ReadFile("../testdata/post-delay-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if digest := sha256.Sum256(data); hex.EncodeToString(digest[:]) != "4cc63bd0fc84ff0fde8a3c6b2f475ba7e4e77074a43efeb6b142282fde72eed9" {
		t.Fatal("T12 Backend fixture provenance changed")
	}
	var fixture struct {
		Graphs map[string]struct {
			SchemaVersion int
			EntryNodeID   string
			Nodes         []map[string]json.RawMessage
			Edges         []ir.Edge
		}
		InputSchema json.RawMessage
		RuntimeIR   map[string]ir.Document
		Cases       []struct {
			Name, Graph, NodeID, DefinitionMinimumVersion, ExpectedMinimumRuntimeVersion string
			PostDelayMS                                                                  json.RawMessage
			ExpectedPostDelayMS                                                          *int64
			ExpectedDiagnostics                                                          []struct {
				Code validation.Code
				Path validation.Path
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	compiler := defaultService(t)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			// The installed catalog is immutable. Exercise the same policy-floor
			// calculation used by compilation/admission for a synthetic higher definition.
			if tc.DefinitionMinimumVersion != "" {
				node := ir.Node{PostDelayMS: *tc.ExpectedPostDelayMS}
				if got := node.MinimumRuntimeVersion(tc.DefinitionMinimumVersion); got != tc.ExpectedMinimumRuntimeVersion {
					t.Fatal("higher definition floor lost")
				}
				return
			}
			graph := fixture.Graphs[tc.Graph]
			nodes := make([]map[string]json.RawMessage, len(graph.Nodes))
			for i, fields := range graph.Nodes {
				nodes[i] = make(map[string]json.RawMessage, len(fields)+1)
				for key, value := range fields {
					nodes[i][key] = value
				}
				var id string
				json.Unmarshal(fields["id"], &id)
				if id == tc.NodeID && tc.PostDelayMS != nil {
					nodes[i]["postDelayMs"] = tc.PostDelayMS
				}
			}
			rawGraph, _ := json.Marshal(map[string]any{"schemaVersion": graph.SchemaVersion, "entryNodeId": graph.EntryNodeID, "nodes": nodes, "edges": graph.Edges})
			got, err := compiler.Compile(rawGraph, fixture.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.ExpectedDiagnostics) > 0 {
				if got.Validation.Status != validation.StatusInvalid || len(got.RuntimeIR) != 0 || len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
					t.Fatal(got)
				}
				for i, want := range tc.ExpectedDiagnostics {
					actual, _ := json.Marshal(got.Validation.Errors[i].Path)
					expected, _ := json.Marshal(want.Path)
					if got.Validation.Errors[i].Code != want.Code || !bytes.Equal(actual, expected) {
						t.Fatal(got.Validation)
					}
				}
				return
			}
			if got.Validation.Status != validation.StatusValid {
				t.Fatal(got.Validation)
			}
			var actual ir.Document
			if err := json.Unmarshal(got.RuntimeIR, &actual); err != nil {
				t.Fatal(err)
			}
			expected := fixture.RuntimeIR[tc.Graph]
			expected.Nodes = append([]ir.Node(nil), expected.Nodes...)
			expected.MinimumRuntimeVersion = tc.ExpectedMinimumRuntimeVersion
			if tc.ExpectedPostDelayMS != nil {
				for i := range expected.Nodes {
					if expected.Nodes[i].ID == tc.NodeID {
						expected.Nodes[i].PostDelayMS = *tc.ExpectedPostDelayMS
					}
				}
			}
			var actualJSON, expectedJSON any
			expectedRaw, _ := json.Marshal(expected)
			json.Unmarshal(got.RuntimeIR, &actualJSON)
			json.Unmarshal(expectedRaw, &expectedJSON)
			if !reflect.DeepEqual(actualJSON, expectedJSON) {
				t.Fatalf("got %s want %s", got.RuntimeIR, expectedRaw)
			}
			if tc.ExpectedPostDelayMS == nil && bytes.Contains(got.RuntimeIR, []byte(`"postDelayMs"`)) {
				t.Fatal("zero field not omitted")
			}
		})
	}
}

func TestControlledLoopBackendParity(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("../testdata/loop-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	// Exact copy of Backend T06 src/routes/workflow-validation/test/fixtures/loop-parity.json.
	const digest = "3d9c41af7ef37caa684260b12c6b38a15349498ddebd23384837cea39de7c642"
	actual := sha256.Sum256(fixture)
	if hex.EncodeToString(actual[:]) != digest {
		t.Fatal("T06 fixture provenance changed")
	}
	var bundle struct {
		EditorGraph editorgraph.Graph
		InputSchema json.RawMessage
		Cases       []struct {
			Name                  string
			OmitNodes             []string
			NodeOverrides         map[string]map[string]json.RawMessage
			ExtraNodes            []editorgraph.Node
			Edges                 []ir.Edge
			Validation            validation.Result
			MinimumRuntimeVersion string
		}
	}
	if err := json.Unmarshal(fixture, &bundle); err != nil || len(bundle.Cases) != 8 {
		t.Fatal("invalid loop bundle", err)
	}
	compiler := defaultService(t)
	assertResult := func(t *testing.T, got, want validation.Result, err error) {
		t.Helper()
		// JSON fixture path indexes decode as float64; compare the public wire values.
		actual, _ := json.Marshal(got)
		expected, _ := json.Marshal(want)
		if err != nil || !bytes.Equal(actual, expected) {
			t.Fatalf("parity got=%s want=%s err=%v", actual, expected, err)
		}
	}
	for _, tc := range bundle.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			graph := bundle.EditorGraph
			graph.Nodes = nil
			for _, node := range bundle.EditorGraph.Nodes {
				omit := false
				for _, id := range tc.OmitNodes {
					omit = omit || id == node.ID
				}
				if omit {
					continue
				}
				raw, _ := json.Marshal(node)
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				for key, value := range tc.NodeOverrides[node.ID] {
					fields[key] = value
				}
				raw, _ = json.Marshal(fields)
				node = editorgraph.Node{}
				if err := json.Unmarshal(raw, &node); err != nil {
					t.Fatal(err)
				}
				graph.Nodes = append(graph.Nodes, node)
			}
			graph.Nodes = append(graph.Nodes, tc.ExtraNodes...)
			if tc.Edges != nil {
				graph.Edges = tc.Edges
			}
			raw, err := json.Marshal(graph)
			if err != nil {
				t.Fatal(err)
			}
			validated, err := compiler.Validate(raw)
			assertResult(t, validated, tc.Validation, err)
			compiled, err := compiler.Compile(raw, bundle.InputSchema)
			assertResult(t, compiled.Validation, tc.Validation, err)
			if tc.Validation.Status == validation.StatusInvalid {
				if len(compiled.RuntimeIR) != 0 {
					t.Fatal("invalid graph returned partial IR")
				}
				return
			}
			var document ir.Document
			if err := json.Unmarshal(compiled.RuntimeIR, &document); err != nil {
				t.Fatal(err)
			}
			if document.MinimumRuntimeVersion != tc.MinimumRuntimeVersion || len(document.Nodes) != len(graph.Nodes) || !reflect.DeepEqual(document.Edges, graph.Edges) {
				t.Fatal("graph expansion/version mismatch", document)
			}
			var root map[string]json.RawMessage
			json.Unmarshal(compiled.RuntimeIR, &root)
			var nodes []map[string]json.RawMessage
			json.Unmarshal(root["nodes"], &nodes)
			for i, node := range nodes {
				if node["editor"] != nil || document.Nodes[i].ID != graph.Nodes[i].ID {
					t.Fatal("editor leaked or node order changed")
				}
			}
		})
	}
}

func TestBindingParity(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("../testdata/binding-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name  string
		Graph json.RawMessage
		Paths []struct {
			Node    int
			Field   string
			Section string
		}
	}
	if err := json.Unmarshal(fixture, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("invalid binding parity fixture: %v", err)
	}
	validator := defaultService(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			graph, _ := editorgraph.Decode(tc.Graph)
			if graph == nil {
				t.Fatal("invalid fixture graph")
			}
			want := valid()
			for _, path := range tc.Paths {
				want.Status = validation.StatusInvalid
				section, code := path.Section, validation.CodeNodeValueBindingInvalid
				switch section {
				case "ports":
					code = validation.CodeSwitchPortEdgeCountInvalid
				case "config":
					code = validation.CodeNodeConfigInvalid
				default:
					section = "bindings"
				}
				want.Errors = append(want.Errors, d(code,
					validation.Path{"nodes", path.Node, section, path.Field}, graph.Nodes[path.Node].ID, ""))
			}
			got, err := validator.Validate(tc.Graph)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v (%v), want %+v", got, err, want)
			}
		})
	}
}

func TestTargetingParity(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("../testdata/targeting-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Type     string
		Config   editorgraph.JSONObject
		Bindings editorgraph.JSONObject
		Paths    [][]string
	}
	if err := json.Unmarshal(fixture, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("invalid targeting parity fixture: %v", err)
	}
	validator := defaultService(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			graph := editorgraph.Graph{
				SchemaVersion: 1,
				EntryNodeID:   "start",
				Nodes: []editorgraph.Node{
					{ID: "start", Type: "flow.start", Config: editorgraph.JSONObject{}, Bindings: editorgraph.JSONObject{}, ErrorPolicy: editorgraph.ErrorPolicyStop, Editor: object()},
					{ID: "target", Type: tc.Type, Config: tc.Config, Bindings: tc.Bindings, ErrorPolicy: editorgraph.ErrorPolicyStop, Editor: object()},
					{ID: "end", Type: "flow.end", Config: editorgraph.JSONObject{}, Bindings: editorgraph.JSONObject{}, ErrorPolicy: editorgraph.ErrorPolicyStop, Editor: object()},
				},
				Edges: []editorgraph.Edge{
					{ID: "e1", SourceNodeID: "start", SourcePort: "success", TargetNodeID: "target"},
					{ID: "e2", SourceNodeID: "target", SourcePort: "success", TargetNodeID: "end"},
				},
			}
			raw, err := json.Marshal(graph)
			if err != nil {
				t.Fatal(err)
			}
			want := valid()
			for _, segments := range tc.Paths {
				code := validation.CodeNodeBindingsInvalid
				if segments[0] == "config" {
					code = validation.CodeNodeConfigInvalid
				} else if tc.Name == "malformed output selector" {
					code = validation.CodeNodeValueBindingInvalid
				}
				path := validation.Path{"nodes", 1}
				for _, segment := range segments {
					path = append(path, segment)
				}
				want.Status = validation.StatusInvalid
				want.Errors = append(want.Errors, d(code, path, "target", ""))
			}
			got, err := validator.Validate(raw)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v (%v), want %+v", got, err, want)
			}
			if tc.Type == constants.ScreenshotNodeType {
				assertScreenshotCompilation(t, validator, raw, tc.Config, tc.Bindings, want)
			}
		})
	}
}

func assertScreenshotCompilation(t *testing.T, validator *validationservice.Service, graph []byte, config, bindings editorgraph.JSONObject, want validation.Result) {
	t.Helper()
	compiled, err := validator.Compile(graph, []byte(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`))
	if err != nil || !reflect.DeepEqual(compiled.Validation, want) {
		t.Fatalf("Screenshot compile diagnostics = %+v, error = %v, want %+v", compiled.Validation, err, want)
	}
	if want.Status == validation.StatusInvalid {
		if len(compiled.RuntimeIR) != 0 {
			t.Fatal("invalid Screenshot compiled to Runtime IR")
		}
		return
	}
	var ir struct {
		Nodes []struct {
			Type, RuntimeHandler string
			Config               editorgraph.JSONObject
			Inputs               map[string]editorgraph.JSONObject
		}
	}
	if err := json.Unmarshal(compiled.RuntimeIR, &ir); err != nil {
		t.Fatal(err)
	}
	node := ir.Nodes[1]
	if node.Type != constants.ScreenshotNodeType || node.RuntimeHandler != node.Type ||
		!reflect.DeepEqual(node.Config, config) || len(node.Inputs) != len(bindings) {
		t.Fatalf("compiled Screenshot did not preserve its contract: %+v", node)
	}
	for field, raw := range bindings {
		var binding editorgraph.JSONObject
		if err := json.Unmarshal(raw, &binding); err != nil {
			t.Fatal(err)
		}
		binding["source"] = binding["kind"]
		delete(binding, "kind")
		if !reflect.DeepEqual(node.Inputs[field], binding) {
			t.Fatalf("compiled input %s did not preserve its source", field)
		}
	}
}

func TestBackendReferenceFixtureHashes(t *testing.T) {
	t.Parallel()

	fixtures := map[string]string{
		"valid-minimal.json": "5b563688cb9268d2354862da75f7d834e5115f1ecbd9152ef91b7e838af7be04",
		"invalid-cycle.json": "8ff462b07d228a1ed18174eb658bd155ac2746609d4a625002ec19a3b57ad61d",
	}
	for name, want := range fixtures {
		contents, err := os.ReadFile("../testdata/backend-reference/f7e6ef8/" + name)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(contents)
		if got := hex.EncodeToString(digest[:]); got != want {
			t.Fatalf("fixture %s hash = %s, want %s", name, got, want)
		}
	}
}

func TestBackendReferenceContractAndServiceParity(t *testing.T) {
	t.Parallel()

	service := defaultService(t)
	base := fixtureRawGraph(t, "valid-minimal.json")
	tests := []struct {
		name string
		raw  func(t *testing.T) []byte
		want validation.Result
	}{
		{name: "valid.minimal", raw: func(*testing.T) []byte { return base }, want: valid()},
		{name: "version.unsupported", raw: mutateObject(base, func(root map[string]any) { root["schemaVersion"] = 2 }), want: invalid(d(validation.CodeGraphSchemaVersionUnsupported, validation.Path{"schemaVersion"}, "", ""))},
		{name: "contract.missing_version", raw: mutateObject(base, func(root map[string]any) { delete(root, "schemaVersion") }), want: invalid(d(validation.CodeEditorGraphContractInvalid, validation.Path{"schemaVersion"}, "", ""))},
		{name: "contract.non_integer_version", raw: mutateObject(base, func(root map[string]any) { root["schemaVersion"] = 1.5 }), want: invalid(d(validation.CodeEditorGraphContractInvalid, validation.Path{"schemaVersion"}, "", ""))},
		{name: "contract.unknown_field", raw: mutateObject(base, func(root map[string]any) { root["unknown"] = true }), want: invalid(d(validation.CodeEditorGraphContractInvalid, validation.Path{}, "", ""))},
		{
			name: "contract.invalid_json_safe_fields",
			raw: mutateObject(base, func(root map[string]any) {
				root["entryNodeId"] = "  "
				node := root["nodes"].([]any)[0].(map[string]any)
				node["type"] = "Start"
				node["config"] = []any{}
			}),
			want: invalid(
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"entryNodeId"}, "", ""),
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"nodes", 0, "config"}, "", ""),
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"nodes", 0, "type"}, "", ""),
			),
		},
		{
			name: "contract.malformed_service_input",
			raw:  func(*testing.T) []byte { return []byte(`{"nodes":[],"unexpected":true}`) },
			want: invalid(
				d(validation.CodeEditorGraphContractInvalid, validation.Path{}, "", ""),
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"edges"}, "", ""),
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"entryNodeId"}, "", ""),
				d(validation.CodeEditorGraphContractInvalid, validation.Path{"schemaVersion"}, "", ""),
			),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := service.Validate(test.raw(t))
			if err != nil {
				t.Fatal(err)
			}
			assertFunctionalResult(t, got, test.want)
		})
	}

	t.Run("limit.content_bytes", func(t *testing.T) {
		t.Parallel()
		_, err := service.Validate(bytes.Repeat([]byte("x"), validation.EditorGraphMaxContentBytes+1))
		if !errors.Is(err, validationservice.ErrPayloadTooLarge) {
			t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
		}
	})
}

func TestBackendReferenceTopologyParity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		graph graphFactory
		want  func(graph *editorgraph.Graph) validation.Result
	}{
		{
			name: "identity.duplicate_node_and_edge",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				graph.Nodes = append(graph.Nodes, graph.Nodes[1])
				graph.Edges = append(graph.Edges, graph.Edges[0])
			}),
			want: fixed(invalid(
				d(validation.CodeEdgeIDDuplicated, validation.Path{"edges", 1, "id"}, "", "edge_01"),
				d(validation.CodeNodeIDDuplicated, validation.Path{"nodes", 2, "id"}, "end_01", ""),
			)),
		},
		{
			name:  "start.none",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) { graph.Nodes[0].Type = "flow.delay" }),
			want: fixed(invalid(
				d(validation.CodeEndNodeUnreachable, validation.Path{"nodes"}, "", ""),
				d(validation.CodeEntryNodeInvalid, validation.Path{"entryNodeId"}, "start_01", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 1}, "end_01", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 0}, "start_01", ""),
				d(validation.CodeStartNodeCountInvalid, validation.Path{"nodes"}, "", ""),
			)),
		},
		{
			name:  "start.wrong_entry",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) { graph.EntryNodeID = "end_01" }),
			want:  fixed(invalid(d(validation.CodeEntryNodeInvalid, validation.Path{"entryNodeId"}, "end_01", ""))),
		},
		{
			name: "start.multiple",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				node := graph.Nodes[0]
				node.ID = "start_02"
				graph.Nodes = append(graph.Nodes, node)
			}),
			want: fixed(invalid(
				d(validation.CodeEndNodeUnreachable, validation.Path{"nodes"}, "", ""),
				d(validation.CodeEntryNodeInvalid, validation.Path{"entryNodeId"}, "start_01", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 1}, "end_01", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 0}, "start_01", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 2}, "start_02", ""),
				d(validation.CodeStartNodeCountInvalid, validation.Path{"nodes"}, "", ""),
			)),
		},
		{
			name: "edge.missing_endpoints",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				graph.Edges = append(graph.Edges,
					editorgraph.Edge{ID: "missing_source", SourceNodeID: "unknown_source", SourcePort: "success", TargetNodeID: "end_01"},
					editorgraph.Edge{ID: "missing_target", SourceNodeID: "start_01", SourcePort: "success", TargetNodeID: "unknown_target"},
				)
			}),
			want: fixed(invalid(
				d(validation.CodeEdgeSourceNodeNotFound, validation.Path{"edges", 1, "sourceNodeId"}, "unknown_source", "missing_source"),
				d(validation.CodeEdgeTargetNodeNotFound, validation.Path{"edges", 2, "targetNodeId"}, "unknown_target", "missing_target"),
			)),
		},
		{
			name: "end.outgoing_edge",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				graph.Edges = append(graph.Edges, editorgraph.Edge{ID: "edge_from_end", SourceNodeID: "end_01", SourcePort: "success", TargetNodeID: "start_01"})
			}),
			want: fixed(invalid(
				d(validation.CodeEndNodeHasOutgoingEdge, validation.Path{"edges", 1, "sourceNodeId"}, "end_01", "edge_from_end"),
				d(validation.CodeGraphCycleDetected, validation.Path{"edges", 1}, "start_01", "edge_from_end"),
				d(validation.CodeStartNodeHasIncomingEdge, validation.Path{"edges", 1, "targetNodeId"}, "start_01", "edge_from_end"),
			)),
		},
		{
			name:  "reachability.disconnected_end",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) { graph.Edges = []editorgraph.Edge{} }),
			want: fixed(invalid(
				d(validation.CodeEndNodeUnreachable, validation.Path{"nodes"}, "", ""),
				d(validation.CodeNodeUnreachable, validation.Path{"nodes", 1}, "end_01", ""),
			)),
		},
		{
			name:  "cycle.self",
			graph: fixtureGraph,
			want:  fixed(invalid(d(validation.CodeGraphCycleDetected, validation.Path{"edges", 1}, "delay_01", "edge_02"))),
		},
		{
			name: "cycle.multiple_nodes",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				delay := editorgraph.Node{ID: "delay_01", Type: "flow.delay", Config: object(), Bindings: object(), ErrorPolicy: editorgraph.ErrorPolicyStop, Editor: editorgraph.JSONObject{"x": json.RawMessage("220"), "y": json.RawMessage("180")}}
				graph.Nodes = append(graph.Nodes[:1], append([]editorgraph.Node{delay}, graph.Nodes[1:]...)...)
				graph.Edges = []editorgraph.Edge{
					{ID: "edge_01", SourceNodeID: "start_01", SourcePort: "success", TargetNodeID: "delay_01"},
					{ID: "edge_02", SourceNodeID: "delay_01", SourcePort: "success", TargetNodeID: "start_01"},
					{ID: "edge_03", SourceNodeID: "delay_01", SourcePort: "success", TargetNodeID: "end_01"},
				}
			}),
			want: fixed(invalid(
				d(validation.CodeGraphCycleDetected, validation.Path{"edges", 1}, "start_01", "edge_02"),
				d(validation.CodeStartNodeHasIncomingEdge, validation.Path{"edges", 1, "targetNodeId"}, "start_01", "edge_02"),
			)),
		},
		{
			name: "limit.nodes",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				graph.Nodes = make([]editorgraph.Node, validation.EditorGraphMaxNodes+1)
				for index := range graph.Nodes {
					graph.Nodes[index] = editorgraph.Node{ID: "node_" + jsonNumber(index), Type: "flow.start", Config: object(), Bindings: object(), ErrorPolicy: editorgraph.ErrorPolicyStop}
				}
			}),
			want: fixed(invalid(d(validation.CodeGraphNodeLimitExceeded, validation.Path{"nodes"}, "", ""))),
		},
		{
			name: "limit.edges",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				baseEdge := graph.Edges[0]
				graph.Edges = make([]editorgraph.Edge, validation.EditorGraphMaxEdges+1)
				for index := range graph.Edges {
					graph.Edges[index] = baseEdge
					graph.Edges[index].ID = "edge_" + jsonNumber(index)
				}
			}),
			want: fixed(invalid(d(validation.CodeGraphEdgeLimitExceeded, validation.Path{"edges"}, "", ""))),
		},
		{
			name: "limit.diagnostics",
			graph: mutateGraph("valid-minimal.json", func(graph *editorgraph.Graph) {
				for index := 0; index < validation.EditorGraphMaxDiagnostics+1; index++ {
					graph.Nodes = append(graph.Nodes, editorgraph.Node{ID: "unreachable_" + jsonNumber(index), Type: "flow.delay", Config: object(), Bindings: object(), ErrorPolicy: editorgraph.ErrorPolicyStop})
				}
			}),
			want: diagnosticLimitResult,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixtureName := "valid-minimal.json"
			if test.name == "cycle.self" {
				fixtureName = "invalid-cycle.json"
			}
			graph := test.graph(t, fixtureName)
			topologyResult := topology.Validate(graph)
			got := validation.BuildResult(topologyResult.Diagnostics, nil)
			assertFunctionalResult(t, got, test.want(graph))
		})
	}
}

func TestBackendReferenceNodeContractParity(t *testing.T) {
	t.Parallel()

	t.Run("catalog.node_and_port", func(t *testing.T) {
		t.Parallel()
		graph := fixtureGraph(t, "valid-minimal.json")
		graph.Edges[0].SourcePort = "unknown"
		registry := registry(t, []nodecontract.Contract{emptyContract("flow.start", "success")})
		got := validation.BuildResult(nodecontract.Validate(graph, registry), nil)
		want := invalid(
			d(validation.CodeEdgeSourcePortNotFound, validation.Path{"edges", 0, "sourcePort"}, "start_01", "edge_01"),
			d(validation.CodeNodePortEdgeCountInvalid, validation.Path{"nodes", 0, "ports", "success"}, "start_01", ""),
			d(validation.CodeNodeTypeNotActive, validation.Path{"nodes", 1, "type"}, "end_01", ""),
		)
		assertFunctionalResult(t, got, want)
	})

	minimum, maximum := 1.0, 10.0
	minLength, maxLength := 2, 4
	configContract := nodecontract.Contract{
		Type: "test.config",
		Config: nodecontract.ConfigSchema{
			Properties: map[string]nodecontract.FieldSchema{
				"requiredValue": {Type: nodecontract.FieldTypeInteger, Minimum: &minimum, Maximum: &maximum},
				"name":          {Type: nodecontract.FieldTypeString, MinLength: &minLength, MaxLength: &maxLength, Pattern: `^[A-Z]+$`},
				"enabled":       {Type: nodecontract.FieldTypeBoolean},
			},
			Required: []string{"requiredValue"},
		},
		OutputPorts: []string{"success"},
	}
	tests := []struct {
		name  string
		value map[string]any
		field string
	}{
		{name: "config.required_missing", value: map[string]any{}, field: "requiredValue"},
		{name: "config.integer_type", value: map[string]any{"requiredValue": 1.5}, field: "requiredValue"},
		{name: "config.integer_maximum", value: map[string]any{"requiredValue": 11}, field: "requiredValue"},
		{name: "config.string_constraints", value: map[string]any{"requiredValue": 5, "name": "wrong"}, field: "name"},
		{name: "config.boolean_type", value: map[string]any{"requiredValue": 5, "name": "ABC", "enabled": "yes"}, field: "enabled"},
		{name: "config.additional_property", value: map[string]any{"requiredValue": 5, "name": "ABC", "extra": true}, field: "extra"},
		{name: "config.empty_property_name", value: map[string]any{"requiredValue": 5, "": true}, field: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			graph := fixtureGraph(t, "valid-minimal.json")
			configured := editorgraph.Node{ID: "configured_01", Type: "test.config", Config: rawObject(t, test.value), Bindings: object(), ErrorPolicy: editorgraph.ErrorPolicyStop}
			graph.Nodes = append(graph.Nodes[:1], append([]editorgraph.Node{configured}, graph.Nodes[1:]...)...)
			graph.Edges[0].TargetNodeID = configured.ID
			graph.Edges = append(graph.Edges, editorgraph.Edge{ID: "edge_configured", SourceNodeID: configured.ID, SourcePort: "success", TargetNodeID: "end_01"})
			registry := registry(t, []nodecontract.Contract{emptyContract("flow.start", "success"), emptyContract("flow.end"), configContract})
			got := validation.BuildResult(nodecontract.Validate(graph, registry), nil)
			want := invalid(d(validation.CodeNodeConfigInvalid, validation.Path{"nodes", 1, "config", test.field}, "configured_01", ""))
			assertFunctionalResult(t, got, want)
		})
	}
}

type graphFactory func(t *testing.T, fixtureName string) *editorgraph.Graph

func mutateGraph(fixtureName string, mutate func(*editorgraph.Graph)) graphFactory {
	return func(t *testing.T, _ string) *editorgraph.Graph {
		graph := fixtureGraph(t, fixtureName)
		mutate(graph)
		return graph
	}
}

func fixtureGraph(t *testing.T, fixtureName string) *editorgraph.Graph {
	t.Helper()
	raw := fixtureRawGraph(t, fixtureName)
	graph, diagnostics := editorgraph.Decode(raw)
	if graph == nil || len(diagnostics) != 0 {
		t.Fatalf("reference fixture did not decode: %+v", diagnostics)
	}
	return graph
}

func fixtureRawGraph(t *testing.T, fixtureName string) []byte {
	t.Helper()
	contents, err := os.ReadFile("../testdata/backend-reference/f7e6ef8/" + fixtureName)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		EditorGraph json.RawMessage `json:"editorGraph"`
	}
	if err := json.Unmarshal(contents, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.EditorGraph
}

func mutateObject(base []byte, mutate func(map[string]any)) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		var object map[string]any
		if err := json.Unmarshal(base, &object); err != nil {
			t.Fatal(err)
		}
		mutate(object)
		raw, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
}

func defaultService(t *testing.T) *validationservice.Service {
	t.Helper()
	registry, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	return validationservice.New(registry)
}

func registry(t *testing.T, contracts []nodecontract.Contract) *nodecontract.Registry {
	t.Helper()
	registry, err := nodecontract.NewRegistry(contracts)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func emptyContract(nodeType string, ports ...string) nodecontract.Contract {
	return nodecontract.Contract{Type: nodeType, Config: nodecontract.ConfigSchema{Properties: map[string]nodecontract.FieldSchema{}}, OutputPorts: ports}
}

func rawObject(t *testing.T, value map[string]any) editorgraph.JSONObject {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object editorgraph.JSONObject
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func object() editorgraph.JSONObject { return editorgraph.JSONObject{} }

func jsonNumber(value int) string {
	return strconv.Itoa(value)
}

func d(code validation.Code, path validation.Path, nodeID, edgeID string) validation.Diagnostic {
	return validation.NewDiagnostic(code, path, nodeID, edgeID)
}

func invalid(diagnostics ...validation.Diagnostic) validation.Result {
	return validation.Result{
		Status:   validation.StatusInvalid,
		Errors:   diagnostics,
		Warnings: []validation.Diagnostic{},
	}
}

func valid() validation.Result {
	return validation.Result{
		Status:   validation.StatusValid,
		Errors:   []validation.Diagnostic{},
		Warnings: []validation.Diagnostic{},
	}
}

func fixed(result validation.Result) func(*editorgraph.Graph) validation.Result {
	return func(*editorgraph.Graph) validation.Result { return result }
}

func diagnosticLimitResult(*editorgraph.Graph) validation.Result {
	diagnostics := make([]validation.Diagnostic, 0, validation.EditorGraphMaxDiagnostics)
	for _, index := range lexicalIntegers(validation.EditorGraphMaxDiagnostics)[:validation.EditorGraphMaxDiagnostics] {
		diagnostics = append(diagnostics, d(
			validation.CodeNodeUnreachable,
			validation.Path{"nodes", index + 2},
			"unreachable_"+jsonNumber(index),
			"",
		))
	}
	return validation.Result{Status: validation.StatusInvalid, Errors: diagnostics, Warnings: []validation.Diagnostic{}, Truncated: true}
}

func lexicalIntegers(maximum int) []int {
	values := []int{0}
	var appendBranch func(int)
	appendBranch = func(prefix int) {
		if prefix > maximum {
			return
		}
		values = append(values, prefix)
		for digit := 0; digit <= 9; digit++ {
			child := prefix*10 + digit
			if child > maximum {
				return
			}
			appendBranch(child)
		}
	}
	for first := 1; first <= 9; first++ {
		appendBranch(first)
	}
	return values
}

func assertFunctionalResult(t *testing.T, got, want validation.Result) {
	t.Helper()
	for index := range got.Errors {
		got.Errors[index].Message = ""
	}
	for index := range got.Warnings {
		got.Warnings[index].Message = ""
	}
	for index := range want.Errors {
		want.Errors[index].Message = ""
	}
	for index := range want.Warnings {
		want.Warnings[index].Message = ""
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Backend reference %s mismatch\ngot:  %#v\nwant: %#v", backendReferenceCommit, got, want)
	}
}

func TestReadTextBackendParity(t *testing.T) {
	testElementQueryParity(t, "../testdata/read-text-parity.json")
}
func TestCheckElementBackendParity(t *testing.T) {
	testElementQueryParity(t, "../testdata/check-element-parity.json")
}
func testElementQueryParity(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		InputSchema, Graph, RuntimeIR json.RawMessage
		Cases                         []struct {
			Name                                 string
			InputSchema                          json.RawMessage
			NodeOverrides, ExpectedNodeOverrides map[string]map[string]json.RawMessage
			ExpectedDiagnostics                  []struct {
				Code validation.Code
				Path validation.Path
			}
		}
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	compiler := defaultService(t)
	for _, tc := range f.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			graph := overrideQueryNodes(t, f.Graph, tc.NodeOverrides)
			schema := f.InputSchema
			if len(tc.InputSchema) > 0 {
				schema = tc.InputSchema
			}
			got, err := compiler.Compile(graph, schema)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.ExpectedDiagnostics) > 0 {
				if got.Validation.Status != validation.StatusInvalid || len(got.RuntimeIR) != 0 || len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
					t.Fatalf("%+v", got)
				}
				for i, want := range tc.ExpectedDiagnostics {
					if got.Validation.Errors[i].Code != want.Code || !sameJSONPath(got.Validation.Errors[i].Path, want.Path) {
						t.Fatalf("%+v", got.Validation)
					}
				}
				return
			}
			expectedRaw := overrideQueryNodes(t, f.RuntimeIR, tc.ExpectedNodeOverrides)
			var expected map[string]json.RawMessage
			json.Unmarshal(expectedRaw, &expected)
			expected["inputSchema"] = schema
			expectedRaw, _ = json.Marshal(expected)
			var actualJSON, expectedJSON any
			json.Unmarshal(got.RuntimeIR, &actualJSON)
			json.Unmarshal(expectedRaw, &expectedJSON)
			if got.Validation.Status != validation.StatusValid || !reflect.DeepEqual(actualJSON, expectedJSON) {
				t.Fatalf("got %s %+v; want %s", got.RuntimeIR, got.Validation, expectedRaw)
			}
		})
	}
}
func overrideQueryNodes(t *testing.T, raw json.RawMessage, overrides map[string]map[string]json.RawMessage) json.RawMessage {
	t.Helper()
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var nodes []map[string]json.RawMessage
	if err := json.Unmarshal(document["nodes"], &nodes); err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		var id string
		json.Unmarshal(node["id"], &id)
		for key, value := range overrides[id] {
			node[key] = value
		}
	}
	document["nodes"], _ = json.Marshal(nodes)
	result, _ := json.Marshal(document)
	return result
}

func sameJSONPath(a, b validation.Path) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func TestReadTextCompilationExample(t *testing.T) {
	data, err := os.ReadFile("../../../examples/t17/compile-read-text.json")
	if err != nil {
		t.Fatal(err)
	}
	var request struct{ EditorGraph, InputSchema json.RawMessage }
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	got, err := defaultService(t).Compile(request.EditorGraph, request.InputSchema)
	if err != nil || got.Validation.Status != validation.StatusValid {
		t.Fatalf("%+v %v", got.Validation, err)
	}
	var doc ir.Document
	if err := json.Unmarshal(got.RuntimeIR, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MinimumRuntimeVersion != "0.5.0" || len(doc.Nodes) != 5 || doc.Nodes[2].Type != "android.read_text" || doc.Nodes[2].TimeoutMS != 30000 {
		t.Fatalf("%+v", doc)
	}
}

func TestCheckElementCompilationExample(t *testing.T) {
	data, err := os.ReadFile("../../../examples/t18/compile-check-element.json")
	if err != nil {
		t.Fatal(err)
	}
	var request struct{ EditorGraph, InputSchema json.RawMessage }
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	got, err := defaultService(t).Compile(request.EditorGraph, request.InputSchema)
	if err != nil || got.Validation.Status != validation.StatusValid {
		t.Fatalf("%+v %v", got.Validation, err)
	}
	var doc ir.Document
	if err := json.Unmarshal(got.RuntimeIR, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MinimumRuntimeVersion != "0.5.0" || len(doc.Nodes) != 7 || doc.Nodes[2].Type != "android.check_element" || doc.Nodes[2].TimeoutMS != 330000 {
		t.Fatalf("%+v", doc)
	}
}

func TestDynamicTargetingBackendParity(t *testing.T) {
	for _, name := range []string{"compile-output-input", "compile-variables"} {
		t.Run("example/"+name, func(t *testing.T) {
			data, err := os.ReadFile("../../../examples/t26/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var request struct{ EditorGraph, InputSchema json.RawMessage }
			if err := json.Unmarshal(data, &request); err != nil {
				t.Fatal(err)
			}
			result, err := defaultService(t).Compile(request.EditorGraph, request.InputSchema)
			var document ir.Document
			minimum := "0.4.0"
			if name == "compile-variables" {
				minimum = "0.5.0"
			}
			if err != nil || result.Validation.Status != validation.StatusValid || json.Unmarshal(result.RuntimeIR, &document) != nil || document.MinimumRuntimeVersion != minimum {
				t.Fatal(result, err)
			}
		})
	}

	data, err := os.ReadFile("../testdata/dynamic-targeting-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name                                string
		EditorGraph, InputSchema, RuntimeIR json.RawMessage
		ExpectedDiagnostics                 []struct {
			Code validation.Code
			Path validation.Path
		}
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	compiler := defaultService(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, err := compiler.Compile(tc.EditorGraph, tc.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Validation.Errors) != len(tc.ExpectedDiagnostics) {
				t.Fatal(got.Validation)
			}
			for i, want := range tc.ExpectedDiagnostics {
				actual, _ := json.Marshal(got.Validation.Errors[i].Path)
				expected, _ := json.Marshal(want.Path)
				if got.Validation.Errors[i].Code != want.Code || !bytes.Equal(actual, expected) {
					t.Fatal(got.Validation)
				}
			}
			if len(tc.ExpectedDiagnostics) > 0 {
				if len(got.RuntimeIR) != 0 {
					t.Fatal("invalid graph compiled")
				}
				return
			}
			var actual, expected any
			if json.Unmarshal(got.RuntimeIR, &actual) != nil || json.Unmarshal(tc.RuntimeIR, &expected) != nil || !reflect.DeepEqual(actual, expected) {
				t.Fatalf("IR differs from Backend fixture: %s", got.RuntimeIR)
			}
		})
	}
}
