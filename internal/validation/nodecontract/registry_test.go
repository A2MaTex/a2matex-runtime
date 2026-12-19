package nodecontract

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/editorgraph"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestRegistryValidOutput(t *testing.T) {
	t.Parallel()
	r, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind string
		output     ir.Object
		valid      bool
	}{
		{"empty Start", "flow.start", ir.Object{}, true},
		{"empty Tap", "android.tap", ir.Object{}, true},
		{"nil object", "flow.start", nil, false},
		{"unknown type", "future.node", ir.Object{}, false},
		{"extra field", "flow.start", ir.Object{"stdout": json.RawMessage(`"secret"`)}, false},
		{"required duration", "flow.delay", ir.Object{}, false},
		{"output has no input maximum", "flow.delay", ir.Object{"durationMs": json.RawMessage(`300001`)}, true},
		{"negative duration", "flow.delay", ir.Object{"durationMs": json.RawMessage(`-1`)}, false},
		{"fractional duration", "flow.delay", ir.Object{"durationMs": json.RawMessage(`1.5`)}, false},
		{"null duration", "flow.delay", ir.Object{"durationMs": json.RawMessage(`null`)}, false},
		{"nil field value", "flow.delay", ir.Object{"durationMs": nil}, false},
		{"integral duration", "flow.delay", ir.Object{"durationMs": json.RawMessage(`10.0`)}, true},
		{"required artifact ID", "android.screenshot", ir.Object{}, false},
		{"non-UUID ID allowed by schema", "android.screenshot", ir.Object{"artifactId": json.RawMessage(`"capture"`)}, true},
		{"empty artifact ID", "android.screenshot", ir.Object{"artifactId": json.RawMessage(`""`)}, false},
		{"extra artifact path", "android.screenshot", ir.Object{"artifactId": json.RawMessage(`"capture"`), "path": json.RawMessage(`"secret"`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := r.ValidOutput(tc.kind, tc.output); got != tc.valid {
				t.Fatalf("ValidOutput = %v, want %v", got, tc.valid)
			}
		})
	}
}

func TestSetVariableInstalledMetadataStrictness(t *testing.T) {
	r, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(r.catalog[constants.SetVariableNodeType])
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*catalogNode){
		func(n *catalogNode) { n.MinimumRuntimeVersion = "0.4.0" },
		func(n *catalogNode) { n.InputSchema.Required = []string{"value"} },
		func(n *catalogNode) { n.InputSchema.DynamicInputs["extra"] = []byte(`{}`) },
		func(n *catalogNode) {
			n.InputSchema.DynamicInputs["variableOperand"] = []byte(`{"bindingKeysFrom":[]}`)
		},
		func(n *catalogNode) {
			f := n.InputSchema.Properties["value"]
			f.Type = FieldTypeString
			n.InputSchema.Properties["value"] = f
		},
	} {
		var node catalogNode
		if err := json.Unmarshal(encoded, &node); err != nil {
			t.Fatal(err)
		}
		if !validVariableDefinition(node) {
			t.Fatal("valid installed contract rejected")
		}
		mutate(&node)
		if validVariableDefinition(node) {
			t.Fatal("malformed installed contract accepted")
		}
	}
}

func TestDefaultRegistryContainsApprovedContracts(t *testing.T) {
	t.Parallel()

	registry, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	wantPorts := map[string][]string{
		"flow.start":                 {"success"},
		"flow.end":                   {},
		"flow.delay":                 {"success", "error"},
		setVariableType:              {"success", "error"},
		waitVariableType:             {"success", "error"},
		switchType:                   {"error"},
		"utility.log":                {"success", "error"},
		constants.SaveReportNodeType: {"success", "error"},
		constants.CallAPINodeType:    {"success", "error"},
		"android.launch_app":         {"success", "error"},
		"android.tap":                {"success", "error"},
		"android.swipe":              {"success", "error"},
		"android.long_press":         {"success", "error"},
		"android.input_text":         {"success", "error"},
		"android.read_text":          {"success", "error"},
		"android.check_element":      {"success", "error"},
		"android.find_item":          {"success", "error"},
		"android.key_event":          {"success", "error"},
		"android.press_back":         {"success", "error"},
		"android.press_home":         {"success", "error"},
		"android.screenshot":         {"success", "error"},
	}
	if len(registry.contracts) != len(wantPorts) {
		t.Fatalf("contract count = %d, want %d", len(registry.contracts), len(wantPorts))
	}
	for nodeType, ports := range wantPorts {
		contract, ok := registry.lookup(nodeType)
		if !ok {
			t.Fatalf("missing contract %q", nodeType)
		}
		if nodeType != setVariableType && nodeType != waitVariableType && nodeType != "android.key_event" &&
			(len(contract.properties) != 0 || len(contract.required) != 0) {
			t.Fatalf("contract %q does not have an empty config schema", nodeType)
		}
		if len(contract.outputPorts) != len(ports) {
			t.Fatalf("contract %q port count = %d, want %d", nodeType, len(contract.outputPorts), len(ports))
		}
		for _, port := range ports {
			if _, ok := contract.outputPorts[port]; !ok {
				t.Fatalf("contract %q missing port %q", nodeType, port)
			}
		}

		// Nested contracts are covered by their Backend parity tests.
		if nodeType == constants.FindItemNodeType || nodeType == constants.CallAPINodeType || nodeType == constants.SaveReportNodeType {
			continue
		}
		empty := &editorgraph.Graph{Nodes: []editorgraph.Node{testContractNode("node", nodeType, map[string]any{})}}
		wantConfigErrors := 0
		wantBindingErrors := 0
		switch nodeType {
		case "android.tap", "android.swipe", "android.long_press", constants.ScreenshotNodeType, switchType:
			wantConfigErrors = 1
		case setVariableType:
			wantConfigErrors = 2
			// Invalid config suppresses speculative operand errors.
			wantBindingErrors = 0
		case waitVariableType, "android.key_event":
			wantConfigErrors = 1
		case "flow.delay", "utility.log", "android.launch_app", "android.input_text", "android.read_text", "android.check_element":
			wantBindingErrors = 1
		}
		if diagnostics := Validate(empty, registry); countValidationCode(diagnostics, validation.CodeNodeConfigInvalid) != wantConfigErrors ||
			countValidationCode(diagnostics, validation.CodeNodeValueBindingInvalid) != wantBindingErrors {
			t.Fatalf("contract %q empty config diagnostics: %+v", nodeType, diagnostics)
		}
		configured := &editorgraph.Graph{Nodes: []editorgraph.Node{testContractNode("node", nodeType, map[string]any{"unexpected": true})}}
		wantUnexpected := wantConfigErrors + 1
		if nodeType == switchType {
			wantUnexpected = 1
		}
		if diagnostics := Validate(configured, registry); countValidationCode(diagnostics, validation.CodeNodeConfigInvalid) != wantUnexpected {
			t.Fatalf("contract %q accepted unexpected config: %+v", nodeType, diagnostics)
		}
	}
}

func TestRegistryRejectsInvalidSystemContracts(t *testing.T) {
	t.Parallel()

	negative := -1
	nan := math.NaN()
	minimum := 2.0
	maximum := 1.0
	minLength := 2
	maxLength := 1
	tests := []struct {
		name      string
		contracts []Contract
	}{
		{name: "empty registry"},
		{name: "empty type", contracts: []Contract{{}}},
		{name: "duplicate type", contracts: []Contract{{Type: "flow.start"}, {Type: "flow.start"}}},
		{name: "empty port", contracts: []Contract{{Type: "flow.start", OutputPorts: []string{""}}}},
		{name: "duplicate port", contracts: []Contract{{Type: "flow.start", OutputPorts: []string{"success", "success"}}}},
		{name: "missing required property", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Required: []string{"missing"}}}}},
		{name: "duplicate required property", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeBoolean}}, Required: []string{"value", "value"}}}}},
		{name: "unsupported type", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: "object"}}}}}},
		{name: "nonfinite bound", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeNumber, Minimum: &nan}}}}}},
		{name: "minimum exceeds maximum", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeNumber, Minimum: &minimum, Maximum: &maximum}}}}}},
		{name: "negative length", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeString, MinLength: &negative}}}}}},
		{name: "minimum length exceeds maximum", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeString, MinLength: &minLength, MaxLength: &maxLength}}}}}},
		{name: "invalid pattern", contracts: []Contract{{Type: "test.config", Config: ConfigSchema{Properties: map[string]FieldSchema{"value": {Type: FieldTypeString, Pattern: "["}}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewRegistry(test.contracts); err == nil {
				t.Fatal("NewRegistry returned no error")
			}
		})
	}
}

func TestRegistryCopiesCallerCollections(t *testing.T) {
	t.Parallel()

	minimum := 1.0
	ports := []string{"success"}
	required := []string{"enabled"}
	properties := map[string]FieldSchema{
		"enabled": {Type: FieldTypeBoolean},
		"count":   {Type: FieldTypeNumber, Minimum: &minimum},
	}
	registry, err := NewRegistry([]Contract{{Type: "test.node", OutputPorts: ports, Config: ConfigSchema{Properties: properties, Required: required}}})
	if err != nil {
		t.Fatal(err)
	}
	ports[0] = "changed"
	required[0] = "changed"
	minimum = 99
	delete(properties, "enabled")
	contract, _ := registry.lookup("test.node")
	if _, ok := contract.outputPorts["success"]; !ok || contract.required[0] != "enabled" {
		t.Fatal("registry changed after caller mutation")
	}
	if _, ok := contract.properties["enabled"]; !ok {
		t.Fatal("registry property changed after caller mutation")
	}
	if got := *contract.properties["count"].Minimum; got != 1 {
		t.Fatalf("registry numeric bound = %v, want 1", got)
	}
}

func TestElementQueryInstalledContracts(t *testing.T) {
	r, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	def, ok := r.CompilationDefinition("android.read_text")
	if !ok || def.RuntimeHandler != "android.read_text" || def.DefaultTimeoutMS != 30000 || def.MinimumRuntimeVersion != "0.3.0" {
		t.Fatalf("%+v", def)
	}
	check, ok := r.CompilationDefinition("android.check_element")
	if !ok || check.DefaultTimeoutMS != 330000 || check.MinimumRuntimeVersion != "0.3.0" {
		t.Fatalf("Check Element metadata: %+v", check)
	}
	node := r.catalog["android.read_text"]
	if len(node.BindingKinds) != 5 || node.InputSchema.Properties["selector_id"].Pattern != "" || node.InputSchema.Properties["selector_id"].MinLength == nil || *node.InputSchema.Properties["selector_id"].MinLength != 1 {
		t.Fatal("Backend resource-ID metadata changed")
	}
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"com.example:id/balance", true}, {"ứng.dụng:id/tiền", true},
		{"com.example:id/a\u0085b", true}, // NEL is not ECMAScript whitespace.
		{"homeLazyColumn", true}, {"com.example:id/a b", true}, {"com.example:id/a\u00a0b", true},
		{"com.example:id/a\ufeffb", true}, {"com.example:id/a\u2028b", true}, {"", false},
	} {
		raw, _ := json.Marshal(tc.id)
		for _, kind := range []string{"android.read_text", "android.check_element"} {
			if r.ValidInputValue(kind, ir.Object{}, "selector_id", raw) != tc.valid {
				t.Fatalf("%s selector %q", kind, tc.id)
			}
		}
	}
}

func TestInstalledFindStaticInputs(t *testing.T) {
	r, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	node := r.catalog[constants.FindItemNodeType]
	if !validFindDefinition(node) {
		t.Fatal("Backend static input definition rejected")
	}
	for _, name := range []string{"containerResourceId", "keyword"} {
		field, known := r.Input(constants.FindItemNodeType, nil, name)
		if !known || !field.Required || field.Schema.Type != FieldTypeString || len(field.Sources) != 5 {
			t.Fatal(name, field)
		}
		for _, value := range []string{`"homeLazyColumn"`, `"Việt 😀"`} {
			if !r.ValidInputValue(constants.FindItemNodeType, nil, name, json.RawMessage(value)) {
				t.Fatal(name, value)
			}
		}
		for _, value := range []string{`""`, `"\ud800"`, `null`, `true`} {
			if r.ValidInputValue(constants.FindItemNodeType, nil, name, json.RawMessage(value)) {
				t.Fatal("invalid input accepted", name, value)
			}
		}
	}
	copy := node
	copy.InputSchema.DynamicInputs = map[string]json.RawMessage{"selectorOperand": json.RawMessage(`{}`)}
	if validFindDefinition(copy) {
		t.Fatal("old dynamic marker accepted")
	}
}

func TestCallAPIInstalledMetadataAndOutputs(t *testing.T) {
	var definitions []json.RawMessage
	if err := json.Unmarshal(catalogV1, &definitions); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, raw := range definitions {
		var object map[string]any
		_ = json.Unmarshal(raw, &object)
		if object["type"] != constants.CallAPINodeType {
			continue
		}
		found = true
		var node catalogNode
		if json.Unmarshal(raw, &node) != nil || !validCallAPIDefinition(node) {
			t.Fatal("invalid installed contract")
		}
		// Compare the same executable projection used for other Runtime nodes.
		fixtureRaw, err := os.ReadFile("../testdata/call-api-parity.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct{ Definition map[string]any }
		if err := json.Unmarshal(fixtureRaw, &fixture); err != nil {
			t.Fatal(err)
		}
		expected := map[string]any{}
		for _, key := range []string{"type", "runtimeHandler", "defaultTimeoutMs", "minimumRuntimeVersion", "capabilities", "inputSchema", "outputSchema"} {
			expected[key] = fixture.Definition[key]
		}
		expected["bindingKinds"] = fixture.Definition["editorHints"].(map[string]any)["bindingKinds"]
		if !reflect.DeepEqual(object, expected) {
			t.Fatal("installed definition differs from Backend fixture")
		}
		object["description"] = "A harmless display-text change"
		object["defaultTimeoutMs"] = float64(constants.CallAPIDefaultTimeoutMS + 1)
		changed, _ := json.Marshal(object)
		if json.Unmarshal(changed, &node) != nil || !validCallAPIDefinition(node) {
			t.Fatal("display/default change rejected by executable-field check")
		}
		node.RuntimeHandler = "other.handler"
		if validCallAPIDefinition(node) {
			t.Fatal("incompatible handler accepted")
		}

	}
	if !found {
		t.Fatal("Call API definition missing")
	}
	registry, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	output := ir.Object{"statusCode": json.RawMessage(`200`), "httpOk": json.RawMessage(`true`), "responseText": json.RawMessage(`"Tiếng Việt 📷"`), "responseTruncated": json.RawMessage(`false`), "uploadedBytes": json.RawMessage(`0`)}
	if !registry.ValidOutput(constants.CallAPINodeType, output) {
		t.Fatal("valid output rejected")
	}
	output["httpOk"] = json.RawMessage(`false`)
	if registry.ValidOutput(constants.CallAPINodeType, output) {
		t.Fatal("inconsistent httpOk accepted")
	}
	output["httpOk"] = json.RawMessage(`true`)
	output["responseText"], _ = json.Marshal(strings.Repeat("📷", constants.CallAPIMaxResponseTextBytes/4+1))
	if registry.ValidOutput(constants.CallAPINodeType, output) {
		t.Fatal("UTF-8 byte bound ignored")
	}
}

func TestSaveReportInstalledContractAndIsolation(t *testing.T) {
	data, err := os.ReadFile("../testdata/save-report-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Definition map[string]any }
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	var definitions []map[string]any
	if err := json.Unmarshal(catalogV1, &definitions); err != nil {
		t.Fatal(err)
	}
	var installed map[string]any
	for _, node := range definitions {
		if node["type"] == constants.SaveReportNodeType {
			installed = node
		}
	}
	expected := make(map[string]any)
	for _, key := range []string{"type", "runtimeHandler", "defaultTimeoutMs", "minimumRuntimeVersion", "capabilities", "inputSchema", "outputSchema"} {
		expected[key] = fixture.Definition[key]
	}
	expected["bindingKinds"] = fixture.Definition["editorHints"].(map[string]any)["bindingKinds"]
	if !reflect.DeepEqual(installed, expected) {
		t.Fatal("Backend projection mismatch")
	}
	encoded, err := json.Marshal(installed)
	if err != nil {
		t.Fatal(err)
	}
	var node catalogNode
	if err := json.Unmarshal(encoded, &node); err != nil || !validReportDefinition(node) {
		t.Fatal(err)
	}
	for _, mutation := range []func(*catalogNode){
		func(n *catalogNode) { n.RuntimeHandler = "other.node" },
		func(n *catalogNode) { n.MinimumRuntimeVersion = "0.3.0" },
		func(n *catalogNode) {
			n.InputSchema.DynamicInputs = map[string]json.RawMessage{"reportValue": json.RawMessage(`{}`)}
		},
		func(n *catalogNode) {
			n.OutputSchema.Properties = map[string]FieldSchema{"saved": {Type: FieldTypeBoolean}}
		},
		func(n *catalogNode) { n.BindingKinds = []string{bindingLiteral} },
		func(n *catalogNode) { n.Capabilities = []string{"network.http.request"} },
		func(n *catalogNode) { b := true; n.InputSchema.AdditionalProperties = &b },
	} {
		var copy catalogNode
		if err := json.Unmarshal(encoded, &copy); err != nil {
			t.Fatal(err)
		}
		mutation(&copy)
		if validReportDefinition(copy) {
			t.Fatal("corrupt definition accepted")
		}
	}
	registry, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	config := ir.Object{"fields": json.RawMessage(`[{"name":"Result","type":"number","inputKey":"result"}]`)}
	input, known := registry.Input(constants.SaveReportNodeType, config, "result")
	if !known || !input.Required || input.Schema.Type != FieldTypeNumber || len(input.Sources) != 5 {
		t.Fatal(input, known)
	}
	input.Sources[0] = "BAD"
	next, _ := registry.Input(constants.SaveReportNodeType, config, "result")
	if slices.Contains(next.Sources, "BAD") {
		t.Fatal("shared binding kinds mutated")
	}
	if _, known := registry.Input(constants.SaveReportNodeType, ir.Object{"fields": json.RawMessage(`[{"name":"Other","type":"string","inputKey":"other"}]`)}, "result"); known {
		t.Fatal("input leaked between configs")
	}
	if !registry.ValidInputValue(constants.SaveReportNodeType, config, "result", json.RawMessage(`0`)) || registry.ValidInputValue(constants.SaveReportNodeType, config, "result", json.RawMessage(`9007199254740992`)) {
		t.Fatal("scalar validation")
	}
	if !registry.ValidOutput(constants.SaveReportNodeType, ir.Object{}) || registry.ValidOutput(constants.SaveReportNodeType, ir.Object{"saved": json.RawMessage(`true`)}) {
		t.Fatal("report values exposed as output")
	}
}
