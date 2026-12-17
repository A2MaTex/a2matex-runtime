package nodecontract

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func validateReports(graph *graphView, emit func(validation.Diagnostic)) error {
	var columns []report.Column
	graph.reports = make(map[int]*report.Config)
	for index, node := range graph.Nodes {
		if node.Type != constants.SaveReportNodeType {
			continue
		}
		config, issues, err := report.DecodeConfig(graph.ctx, node.Config)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			emit(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, append(node.path(index, "config"), issue...), node.ID, ""))
		}
		if config == nil {
			continue
		}
		graph.reports[index] = config
		next := config.Columns()
		budget, err := config.LiteralBudgetValid(graph.ctx, node.Inputs, node.form.source)
		if err != nil {
			return err
		}
		if (columns != nil && !slices.Equal(columns, next)) || !budget {
			emit(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, node.path(index, "config", "fields"), node.ID, ""))
		}
		if columns == nil {
			columns = next
		}
	}
	return graph.ctx.Err()
}

func validReportDefinition(node catalogNode) bool {
	kinds := []string{bindingLiteral, bindingWorkflowInput, bindingNodeOutput, bindingFlowVariable, bindingGlobalVariable}
	comparison, valid := ir.CompareVersions(node.MinimumRuntimeVersion, constants.SaveReportMinimumVersion)
	if node.RuntimeHandler != constants.SaveReportNodeType || !valid || comparison < 0 ||
		len(node.Capabilities) != 0 || !slices.Equal(node.BindingKinds, kinds) ||
		len(node.InputSchema.Properties) != 0 || len(node.InputSchema.Required) != 0 || len(node.InputSchema.DynamicInputs) != 1 ||
		len(node.OutputSchema.Properties) != 0 || len(node.OutputSchema.Required) != 0 || len(node.OutputSchema.DynamicInputs) != 0 ||
		node.InputSchema.AdditionalProperties == nil || *node.InputSchema.AdditionalProperties ||
		node.OutputSchema.AdditionalProperties == nil || *node.OutputSchema.AdditionalProperties {
		return false
	}
	const descriptor = `{
		"bindingKeyFrom":"config.fields[].inputKey",
		"valueTypeFrom":"config.fields[].type",
		"bindingKinds":{
			"LITERAL":{"fields":{"value":{"types":["string","number","boolean"]}}},
			"WORKFLOW_INPUT":{"fields":["inputName"]},
			"NODE_OUTPUT":{"fields":["nodeId","field"]},
			"FLOW_VARIABLE":{"fields":["name"]},
			"GLOBAL_VARIABLE":{"fields":["name"]}
		}
	}`
	var actual, expected any
	if json.Unmarshal(node.InputSchema.DynamicInputs["reportValue"], &actual) != nil || json.Unmarshal([]byte(descriptor), &expected) != nil {
		return false
	}
	a, _ := json.Marshal(actual)
	b, _ := json.Marshal(expected)
	return bytes.Equal(a, b)
}
