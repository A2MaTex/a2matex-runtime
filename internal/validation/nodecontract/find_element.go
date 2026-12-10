package nodecontract

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func findConfig(ctx context.Context, config ir.Object) (elementquery.Config, bool) {
	parsed, issues, err := elementquery.DecodeConfig(ctx, config)
	return parsed, err == nil && len(issues) == 0
}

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

func findInput(predicate elementquery.Predicate) compiledField {
	return compiledField{FieldSchema: FieldSchema{Type: FieldType(elementquery.PredicateType(predicate))}}
}

// The installed marker declares understood structure, not publisher-supplied paths to execute.
func validFindDefinition(node catalogNode) bool {
	var marker map[string]json.RawMessage
	if len(node.InputSchema.DynamicInputs) != 1 || json.Unmarshal(node.InputSchema.DynamicInputs["selectorOperand"], &marker) != nil || len(marker) != 3 {
		return false
	}
	var paths, kinds []string
	var valueType string
	if json.Unmarshal(marker["bindingKeyFrom"], &paths) != nil ||
		json.Unmarshal(marker["valueTypeFrom"], &valueType) != nil ||
		json.Unmarshal(marker["bindingKinds"], &kinds) != nil {
		return false
	}
	wantPaths := []string{"config.container.steps[].predicates[].inputKey", "config.item.steps[].predicates[].inputKey", "config.conditions[].steps[].predicates[].inputKey", "config.target.query.steps[].predicates[].inputKey"}
	wantKinds := []string{bindingLiteral, bindingWorkflowInput, bindingNodeOutput, bindingFlowVariable, bindingGlobalVariable}
	validKinds := func(values []string) bool {
		if len(values) != len(wantKinds) {
			return false
		}
		for _, kind := range wantKinds {
			if !slices.Contains(values, kind) {
				return false
			}
		}
		return true
	}
	comparison, valid := ir.CompareVersions(node.MinimumRuntimeVersion, constants.FindElementMinimumRuntimeVersion)
	return node.RuntimeHandler == constants.FindElementNodeType && valid && comparison >= 0 &&
		len(node.InputSchema.Properties) == 0 && len(node.InputSchema.Required) == 0 &&
		slices.Equal(paths, wantPaths) && valueType == "predicate.attribute" && validKinds(kinds) && validKinds(node.BindingKinds)
}
