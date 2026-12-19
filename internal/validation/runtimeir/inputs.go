package runtimeir

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func (c *checks) validateInputs(document *ir.Document, schema *nodecontract.WorkflowInputs, rawInputs []json.RawMessage, definitions *nodecontract.Registry, requests map[int]*callapi.Config) []InputValues {
	if schema == nil {
		return nil
	}
	inputs := make([]InputValues, len(rawInputs))
	invalid := make([]map[string]bool, len(rawInputs))
	for index, raw := range rawInputs {
		if c.ctx.Err() != nil {
			return nil
		}
		path := validation.Path{"devices", index, "inputs"}
		var values InputValues
		if !utf8.Valid(raw) || json.Unmarshal(raw, &values) != nil || values == nil {
			c.add(validation.NewDiagnostic(validation.CodeWorkflowInputInvalid, path, "", ""))
			continue
		}
		inputs[index] = values
		invalid[index] = make(map[string]bool)
		for name := range schema.Required {
			if _, present := values[name]; !present {
				invalid[index][name] = true
				c.add(validation.NewDiagnostic(validation.CodeWorkflowInputInvalid, appendPath(path, name), "", ""))
			}
		}
		for name, value := range values {
			if c.ctx.Err() != nil {
				return nil
			}
			if !schema.ValueValid(name, value) {
				invalid[index][name] = true
				c.add(validation.NewDiagnostic(validation.CodeWorkflowInputInvalid, appendPath(path, name), "", ""))
			}
		}
	}
	for nodeIndex, node := range document.Nodes {
		var requestInputs map[string]callapi.Input
		if node.Type == constants.CallAPINodeType {
			if config := requests[nodeIndex]; config != nil {
				requestInputs = config.Inputs()
			} else {
				continue
			}
		}
		var reportInputs map[string]string
		var variableInputs map[string]variableoperation.Input
		if node.Type == constants.SetVariableNodeType {
			config, _, _ := variableoperation.DecodeConfig(c.ctx, node.Config)
			if config == nil {
				continue
			}
			variableInputs = make(map[string]variableoperation.Input)
			for _, input := range config.Inputs() {
				variableInputs[input.Key] = input
			}
		}
		if node.Type == constants.SaveReportNodeType {
			config, _, _ := report.DecodeConfig(c.ctx, node.Config)
			if config == nil {
				continue
			}
			reportInputs = config.Inputs()
		}
		valueValid := func(name string, raw json.RawMessage) bool {
			if variableInputs != nil {
				input, known := variableInputs[name]
				return known && variableoperation.ValidValue(raw, input.Numeric)
			}
			if reportInputs != nil {
				kind, known := reportInputs[name]
				return known && report.ValidValue(raw, kind)
			}
			if requestInputs != nil {
				in, known := requestInputs[name]
				return known && callapi.ValidValue(raw, in.Location)
			}
			return definitions.ValidInputValue(node.Type, node.Config, name, raw)
		}
		if c.ctx.Err() != nil {
			return nil
		}
		for name, raw := range node.Inputs {
			if c.ctx.Err() != nil {
				return nil
			}
			var source ir.Object
			_ = json.Unmarshal(raw, &source)
			tag := sourceString(source["source"])
			if tag == constants.InputSourceLiteral {
				if valueValid(name, source["value"]) {
					c.adapterInput(node, name, source["value"], validation.Path{"runtimeIr", "nodes", nodeIndex, "inputs", name, "value"})
				}
				continue
			}
			if tag != constants.InputSourceWorkflowInput {
				continue
			}
			inputName := sourceString(source["inputName"])
			var contract nodecontract.InputContract
			var known bool
			if variableInputs != nil {
				input, found := variableInputs[name]
				known = found
				if input.Numeric {
					contract.Schema.Type = nodecontract.FieldTypeNumber
				}
				contract.Required = true
				contract.Sources = []string{constants.InputSourceWorkflowInput}
			} else if reportInputs != nil {
				kind, found := reportInputs[name]
				known = found
				contract.Schema.Type = nodecontract.FieldType(kind)
				contract.Required = true
				contract.Sources = []string{constants.InputSourceWorkflowInput}
			} else if requestInputs != nil {
				_, known = requestInputs[name]
				contract.Required = true
				contract.Sources = []string{constants.InputSourceWorkflowInput}
			} else {
				contract, known = definitions.Input(node.Type, node.Config, name)
			}
			fieldType, declared := schema.Properties[inputName]
			if !known || !declared || !slices.Contains(contract.Sources, tag) {
				continue
			}
			compatible := contract.Schema.Type == fieldType
			if node.Type == constants.SaveReportNodeType {
				compatible = report.AcceptsType(string(contract.Schema.Type), string(fieldType))
			}
			if node.Type == constants.SetVariableNodeType {
				compatible = variableoperation.AcceptsType(string(fieldType), contract.Schema.Type == nodecontract.FieldTypeNumber)
			}
			if contract.Schema.Type != "" && !compatible {
				continue
			}
			if contract.Required && !schema.Required[inputName] {
				// The shared contract checker diagnoses static requiredness first.
				continue
			}
			for deviceIndex, values := range inputs {
				if c.ctx.Err() != nil {
					return nil
				}
				if values == nil || invalid[deviceIndex][inputName] {
					continue
				}
				value, present := values[inputName]
				path := validation.Path{"devices", deviceIndex, "inputs", inputName}
				if !present || !valueValid(name, value) {
					c.add(validation.NewDiagnostic(validation.CodeNodeValueBindingInvalid, path, node.ID, ""))
					continue
				}
				c.adapterInput(node, name, value, path)
			}
		}
	}
	return inputs
}

func (c *checks) adapterInput(node ir.Node, field string, raw json.RawMessage, path validation.Path) {
	unsupported := false
	switch node.Type {
	case "android.input_text":
		if field == "text" {
			unsupported = (adb.InputTextCommand{Text: sourceString(raw)}).Validate() != nil
		}
	case "android.long_press":
		if field == "durationMs" {
			var duration float64
			_ = json.Unmarshal(raw, &duration)
			unsupported = duration > constants.MaxAndroidLongPressDurationMS
		}
	}
	if unsupported {
		c.add(validation.NewDiagnostic(validation.CodeNodeExecutionInputUnsupported, path, node.ID, ""))
	}
}

func sourceString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}
