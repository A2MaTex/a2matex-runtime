package nodecontract

import (
	"encoding/json"
	"math"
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

func TestDefaultRegistryContainsApprovedContracts(t *testing.T) {
	t.Parallel()

	registry, err := NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	wantPorts := map[string][]string{
		"flow.start":            {"success"},
		"flow.end":              {},
		"flow.delay":            {"success", "error"},
		setVariableType:         {"success", "error"},
		waitVariableType:        {"success", "error"},
		switchType:              {"error"},
		"utility.log":           {"success", "error"},
		"android.launch_app":    {"success", "error"},
		"android.tap":           {"success", "error"},
		"android.swipe":         {"success", "error"},
		"android.long_press":    {"success", "error"},
		"android.input_text":    {"success", "error"},
		"android.read_text":     {"success", "error"},
		"android.check_element": {"success", "error"},
		"android.find_element":  {"success", "error"},
		"android.key_event":     {"success", "error"},
		"android.press_back":    {"success", "error"},
		"android.press_home":    {"success", "error"},
		"android.screenshot":    {"success", "error"},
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

		// Nested contracts are covered by Find parity tests.
		if nodeType == constants.FindElementNodeType {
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
			wantBindingErrors = 1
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
	node := r.catalog[constants.FindElementNodeType]
	if !validFindDefinition(node) {
		t.Fatal("Backend static input definition rejected")
	}
	for _, name := range []string{"containerResourceId", "keyword"} {
		field, known := r.Input(constants.FindElementNodeType, nil, name)
		if !known || !field.Required || field.Schema.Type != FieldTypeString || len(field.Sources) != 5 {
			t.Fatal(name, field)
		}
		for _, value := range []string{`"homeLazyColumn"`, `"Việt 😀"`} {
			if !r.ValidInputValue(constants.FindElementNodeType, nil, name, json.RawMessage(value)) {
				t.Fatal(name, value)
			}
		}
		for _, value := range []string{`""`, `"\ud800"`, `null`, `true`} {
			if r.ValidInputValue(constants.FindElementNodeType, nil, name, json.RawMessage(value)) {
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
