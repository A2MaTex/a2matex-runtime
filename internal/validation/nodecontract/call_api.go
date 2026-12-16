package nodecontract

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func validateCallAPI(ctx context.Context, node nodeView, index int, report func(validation.Diagnostic)) (*callapi.Config, error) {
	raw, err := json.Marshal(node.Config)
	if err != nil {
		return nil, err
	}
	c, issues := callapi.Decode(ctx, raw)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, issue := range issues {
		report(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, append(node.path(index, "config"), issue...), node.ID, ""))
	}
	if c != nil && !c.LiteralBudgetsValid(node.Inputs, node.form.source) {
		report(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, node.path(index, "config"), node.ID, ""))
	}
	if node.RetryPolicy.MaxAttempts != 1 || node.RetryPolicy.DelayMS != 0 {
		report(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, node.path(index, "retryPolicy"), node.ID, ""))
	}
	return c, nil
}

// Validate the executable fields, as with Find Item. Display metadata is irrelevant.
func validCallAPIDefinition(node catalogNode) bool {
	comparison, valid := ir.CompareVersions(node.MinimumRuntimeVersion, constants.CallAPIMinimumVersion)
	if node.RuntimeHandler != constants.CallAPINodeType || !valid || comparison < 0 ||
		!slices.Equal(node.Capabilities, []string{constants.CallAPINodeType}) {
		return false
	}
	if len(node.InputSchema.Properties) != 1 || !slices.Equal(node.InputSchema.Required, []string{"requestPath"}) ||
		len(node.InputSchema.DynamicInputs) != 1 || node.InputSchema.DynamicInputs["requestValue"] == nil {
		return false
	}
	path := node.InputSchema.Properties["requestPath"]
	if path.Type != FieldTypeString || path.MinLength == nil || *path.MinLength != 1 {
		return false
	}
	kinds := []string{bindingLiteral, bindingWorkflowInput, bindingNodeOutput, bindingFlowVariable, bindingGlobalVariable}
	if len(node.BindingKinds) != len(kinds) {
		return false
	}
	for _, kind := range kinds {
		if !slices.Contains(node.BindingKinds, kind) {
			return false
		}
	}
	outputs := map[string]FieldType{"statusCode": FieldTypeInteger, "httpOk": FieldTypeBoolean, "responseText": FieldTypeString, "responseTruncated": FieldTypeBoolean, "uploadedBytes": FieldTypeInteger}
	if len(node.OutputSchema.Properties) != len(outputs) || len(node.OutputSchema.Required) != len(outputs) {
		return false
	}
	for name, kind := range outputs {
		if node.OutputSchema.Properties[name].Type != kind || !slices.Contains(node.OutputSchema.Required, name) {
			return false
		}
	}
	return true
}
