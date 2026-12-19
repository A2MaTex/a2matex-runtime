package nodecontract

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// catalogV1 is the Backend BASIC_NODE_DEFINITIONS projection captured for this build.
//
//go:embed catalog_v1.json
var catalogV1 []byte

var catalogCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type CompilationDefinition struct {
	RuntimeHandler        string
	DefaultTimeoutMS      int64
	MinimumRuntimeVersion string
	Capabilities          []string
}

type catalogNode struct {
	Type string
	CompilationDefinition
	BindingKinds   []string
	InputSchema    ConfigSchema
	OutputSchema   ConfigSchema
	inputs         map[string]compiledField
	outputs        compiledContract
	dynamicOperand compiledField
}

func (r *Registry) installCatalog() error {
	var nodes []catalogNode
	if err := json.Unmarshal(catalogV1, &nodes); err != nil {
		return fmt.Errorf("decode installed node catalog: %w", err)
	}
	r.catalog = make(map[string]catalogNode, len(nodes))
	for _, node := range nodes {
		if _, ok := r.contracts[node.Type]; !ok || r.catalog[node.Type].Type != "" ||
			!validCatalogCode(node.RuntimeHandler) || !versionPattern.MatchString(node.MinimumRuntimeVersion) ||
			node.DefaultTimeoutMS < 1 || node.DefaultTimeoutMS > validation.NodeTimeoutMaxMS || node.Capabilities == nil {
			return fmt.Errorf("invalid installed definition for %q", node.Type)
		}
		for _, capability := range node.Capabilities {
			if !validCatalogCode(capability) {
				return fmt.Errorf("invalid installed capability for %q", node.Type)
			}
		}
		input, err := compileContract(Contract{Config: node.InputSchema})
		if err != nil {
			return fmt.Errorf("invalid installed inputs for %q: %w", node.Type, err)
		}
		node.inputs = input.properties
		output, err := compileContract(Contract{Config: node.OutputSchema})
		if err != nil {
			return fmt.Errorf("invalid installed outputs for %q: %w", node.Type, err)
		}
		node.outputs = output
		if node.Type == switchType {
			var operand FieldSchema
			if json.Unmarshal(node.InputSchema.DynamicInputs["ruleOperand"], &operand) != nil {
				return fmt.Errorf("invalid installed Switch operand definition")
			}
			compiled, err := compileField(operand)
			if err != nil {
				return fmt.Errorf("invalid installed Switch operand: %w", err)
			}
			node.dynamicOperand = compiled
		}
		if node.Type == constants.CallAPINodeType && !validCallAPIDefinition(node) {
			return fmt.Errorf("invalid installed Call API definition")
		}
		if node.Type == constants.FindItemNodeType && !validFindDefinition(node) {
			return fmt.Errorf("invalid installed Find Item operand definition")
		}
		if node.Type == constants.SaveReportNodeType && !validReportDefinition(node) {
			return fmt.Errorf("invalid installed Save Report definition")
		}
		if node.Type == constants.SetVariableNodeType && !validVariableDefinition(node) {
			return fmt.Errorf("invalid installed Set Variable definition")
		}
		r.catalog[node.Type] = node
	}
	if len(r.catalog) != len(r.contracts) {
		return fmt.Errorf("installed catalog and validator have different node inventories")
	}
	return nil
}

func (r *Registry) CompilationDefinition(nodeType string) (CompilationDefinition, bool) {
	node, ok := r.catalog[nodeType]
	definition := node.CompilationDefinition
	definition.Capabilities = slices.Clone(definition.Capabilities)
	return definition, ok
}

// ValidOutput checks a strict output object against the installed compiled fields.
func (r *Registry) ValidOutput(nodeType string, output ir.Object) bool {
	node, known := r.catalog[nodeType]
	if !known || output == nil {
		return false
	}
	for _, name := range node.outputs.required {
		if _, present := output[name]; !present {
			return false
		}
	}
	for name, value := range output {
		field, declared := node.outputs.properties[name]
		if !declared || !validValue(value, field) {
			return false
		}
	}
	if nodeType == constants.CallAPINodeType {
		var text string
		_ = json.Unmarshal(output["responseText"], &text)
		var status int
		_ = json.Unmarshal(output["statusCode"], &status)
		var ok bool
		_ = json.Unmarshal(output["httpOk"], &ok)
		return len(text) <= constants.CallAPIMaxResponseTextBytes && ok == (status >= 200 && status < 300)
	}
	return true
}

// ValidOutputForConfig derives named HTTP outputs from this producer's admitted config.
func (r *Registry) ValidOutputForConfig(ctx context.Context, nodeType string, config ir.Object, output ir.Object) bool {
	if nodeType != constants.CallAPINodeType || config == nil {
		return r.ValidOutput(nodeType, output)
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return false
	}
	c, issues := callapi.Decode(ctx, raw)
	if len(issues) != 0 || !c.ValidResponseOutputs(output) {
		return false
	}
	base := make(ir.Object)
	for key, value := range output {
		if callapi.BaseOutput(key) {
			base[key] = value
		}
	}
	return r.ValidOutput(nodeType, base)
}

func validCatalogCode(value string) bool {
	return len(value) <= validation.NodeTypeMaxLength && catalogCodePattern.MatchString(value)
}
