package nodecontract

import (
	"context"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func validateFindConfig(ctx context.Context, node nodeView, index int, report func(validation.Diagnostic)) error {
	_, issues, err := elementquery.DecodeConfig(ctx, node.Config)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		path := append(node.path(index, "config"), issue...)
		report(validation.NewDiagnostic(validation.CodeNodeConfigInvalid, path, node.ID, ""))
	}
	return nil
}

// Find now declares ordinary static string inputs; no executable query descriptor.
func validFindDefinition(node catalogNode) bool {
	fields := []string{"containerResourceId", "keyword"}
	if len(node.InputSchema.DynamicInputs) != 0 || len(node.InputSchema.Properties) != len(fields) || len(node.InputSchema.Required) != len(fields) {
		return false
	}
	for _, name := range fields {
		field, known := node.InputSchema.Properties[name]
		if !known || field.Type != FieldTypeString || field.MinLength == nil || *field.MinLength != 1 || !slices.Contains(node.InputSchema.Required, name) {
			return false
		}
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
	comparison, valid := ir.CompareVersions(node.MinimumRuntimeVersion, constants.FindElementMinimumRuntimeVersion)
	return node.RuntimeHandler == constants.FindElementNodeType && valid && comparison >= 0
}
