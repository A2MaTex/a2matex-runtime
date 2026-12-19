package nodecontract

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// InputContract is an owned view of one static or instance-derived node input.
type InputContract struct {
	Schema   FieldSchema
	Required bool
	Sources  []string
}

func (r *Registry) inputField(nodeType string, config ir.Object, name string) (compiledField, bool) {
	return r.inputFieldFor(nodeType, config, name, nil)
}

func (r *Registry) inputFieldFor(nodeType string, config ir.Object, name string, requestInputs map[string]callapi.Input) (compiledField, bool) {
	definition, known := r.catalog[nodeType]
	if !known {
		return compiledField{}, false
	}
	if modes := targetingInputs[nodeType]; modes != nil {
		field, ok := modes[bindingString(config[targetModeField])][name]
		return field, ok
	}
	if nodeType == constants.SetVariableNodeType {
		c, _, _ := variableoperation.DecodeConfig(context.Background(), config)
		if c == nil {
			return compiledField{}, false
		}
		for _, input := range c.Inputs() {
			if input.Key == name {
				return variableField(definition, input), true
			}
		}
		return compiledField{}, false
	}
	if nodeType == constants.CallAPINodeType {
		if requestInputs == nil {
			c := decodedCallAPI(config)
			if c == nil {
				return compiledField{}, false
			}
			requestInputs = c.Inputs()
		}
		in, ok := requestInputs[name]
		if !ok {
			return compiledField{}, false
		}
		field := compiledField{FieldSchema: FieldSchema{BindingKinds: map[string]json.RawMessage{bindingLiteral: nil, bindingWorkflowInput: nil, bindingNodeOutput: nil, bindingFlowVariable: nil, bindingGlobalVariable: nil}}}
		if !callapi.AcceptsType(in.Location, "number") {
			field.Type = FieldTypeString
		}
		return field, true
	}
	if nodeType == constants.SaveReportNodeType {
		c, _, _ := report.DecodeConfig(context.Background(), config)
		if c == nil {
			return compiledField{}, false
		}
		kind, known := c.Inputs()[name]
		return compiledField{FieldSchema: FieldSchema{Type: FieldType(kind)}}, known
	}
	if field, ok := definition.inputs[name]; ok {
		return field, true
	}
	if nodeType == switchType {
		rules := switchRules(nodeView{Config: config})
		operator, ok := rules[name]
		if ok && needsOperand(operator) {
			return definition.dynamicOperand, true
		}
	}
	return compiledField{}, false
}

func (r *Registry) inputKinds(nodeType string, field compiledField) []string {
	if len(field.BindingKinds) == 0 {
		return slices.Clone(r.catalog[nodeType].BindingKinds)
	}
	kinds := make([]string, 0, len(field.BindingKinds))
	for kind := range field.BindingKinds {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return kinds
}

func (r *Registry) Input(nodeType string, config ir.Object, name string) (InputContract, bool) {
	field, known := r.inputField(nodeType, config, name)
	if !known {
		return InputContract{}, false
	}
	required := slices.Contains(r.catalog[nodeType].InputSchema.Required, name)
	if nodeType == constants.SetVariableNodeType || nodeType == constants.SaveReportNodeType || nodeType == constants.CallAPINodeType || targetingInputs[nodeType] != nil || (nodeType == switchType && name != "value") {
		required = true
	}
	return InputContract{Schema: cloneFieldSchema(field.FieldSchema), Required: required,
		Sources: r.inputKinds(nodeType, field)}, true
}

func (r *Registry) ValidInputValue(nodeType string, config ir.Object, name string, value json.RawMessage) bool {
	if nodeType == constants.CallAPINodeType {
		c := decodedCallAPI(config)
		if c == nil {
			return false
		}
		in, ok := c.Inputs()[name]
		return ok && callapi.ValidValue(value, in.Location)
	}
	field, known := r.inputField(nodeType, config, name)
	if nodeType == constants.SetVariableNodeType {
		return known && variableoperation.ValidValue(value, field.Type == FieldTypeNumber)
	}
	if nodeType == constants.SaveReportNodeType {
		return known && report.ValidValue(value, string(field.Type))
	}
	return known && validValue(value, field) && (nodeType != constants.FindItemNodeType || elementquery.ValidFindInput(value))
}

func decodedCallAPI(config ir.Object) *callapi.Config {
	raw, err := json.Marshal(config)
	if err != nil {
		return nil
	}
	c, _ := callapi.Decode(context.Background(), raw)
	return c
}
