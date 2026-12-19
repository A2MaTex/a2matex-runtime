package nodecontract

import (
	"bytes"
	"encoding/json"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func validateVariableConfig(graph *graphView, node nodeView, index int, emit func(validation.Diagnostic)) error {
	config, issues, err := variableoperation.DecodeConfig(graph.ctx, node.Config)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		emit(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, append(node.path(index, "config"), issue...), node.ID, ""))
	}
	if graph.variables == nil {
		graph.variables = make(map[int]*variableoperation.Config)
	}
	graph.variables[index] = config
	return nil
}

func variableField(definition catalogNode, input variableoperation.Input) compiledField {
	field := definition.inputs["value"]
	field.Type = ""
	if input.Numeric {
		field.Type = FieldTypeNumber
	}
	return field
}

func validVariableDefinition(node catalogNode) bool {
	comparison, valid := ir.CompareVersions(node.MinimumRuntimeVersion, constants.RuntimeIRVariableOperationsMinimumVersion)
	if !valid || comparison < 0 || node.RuntimeHandler != constants.SetVariableNodeType || len(node.Capabilities) != 0 || len(node.BindingKinds) != 0 ||
		len(node.InputSchema.Properties) != 1 || len(node.InputSchema.Required) != 0 || len(node.InputSchema.DynamicInputs) != 1 ||
		len(node.OutputSchema.Properties) != 0 || len(node.OutputSchema.Required) != 0 || len(node.OutputSchema.DynamicInputs) != 0 ||
		node.InputSchema.AdditionalProperties == nil || *node.InputSchema.AdditionalProperties ||
		node.OutputSchema.AdditionalProperties == nil || *node.OutputSchema.AdditionalProperties {
		return false
	}
	value := node.InputSchema.Properties["value"]
	if value.Type != "" || value.Minimum != nil || value.Maximum != nil || value.MinLength != nil || value.MaxLength != nil || value.Pattern != "" || len(value.Enum) != 0 {
		return false
	}
	const kinds = `{"LITERAL":{"fields":{"value":{"types":["string","number","boolean"]}}},"WORKFLOW_INPUT":{"fields":["inputName"]},"NODE_OUTPUT":{"fields":["nodeId","field"]},"FLOW_VARIABLE":{"fields":["name"]},"GLOBAL_VARIABLE":{"fields":["name"]}}`
	var expectedKinds map[string]json.RawMessage
	if json.Unmarshal([]byte(kinds), &expectedKinds) != nil {
		return false
	}
	expected, err := json.Marshal(expectedKinds)
	actual, actualErr := json.Marshal(node.InputSchema.Properties["value"].BindingKinds)
	if err != nil || actualErr != nil || !bytes.Equal(actual, expected) {
		return false
	}
	expectedDescriptor, err := json.Marshal(map[string]any{
		"bindingKeysFrom": []string{"config.initialInputKey", "config.steps[].inputKey", "config.parts[].inputKey"},
		"bindingKinds":    expectedKinds,
	})
	var actualDescriptor any
	if err != nil || json.Unmarshal(node.InputSchema.DynamicInputs["variableOperand"], &actualDescriptor) != nil {
		return false
	}
	actual, err = json.Marshal(actualDescriptor)
	return err == nil && bytes.Equal(actual, expectedDescriptor)
}
