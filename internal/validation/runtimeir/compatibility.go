package runtimeir

import (
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func (v *Validator) compatibility(c *checks, document *ir.Document, hasCycle bool, requests map[int]*callapi.Config) {
	minimum := "0.0.0"
	if hasCycle {
		minimum = constants.RuntimeIRControlledLoopMinimumVersion
	}
	capabilities := []string{}
	seen := make(map[string]bool)
	allKnown := true
	for index, node := range document.Nodes {
		if c.ctx.Err() != nil {
			return
		}
		definition, known := v.definitions.CompilationDefinition(node.Type)
		if !known {
			allKnown = false
			continue
		}
		if node.RuntimeHandler != definition.RuntimeHandler {
			c.add(validation.NewDiagnostic(validation.CodeNodeRuntimeHandlerInvalid,
				validation.Path{"runtimeIr", "nodes", index, "runtimeHandler"}, node.ID, ""))
		} else if _, enabled := v.handlers.Lookup(node.Type, node.RuntimeHandler); !enabled {
			c.add(validation.NewDiagnostic(validation.CodeNodeRuntimeHandlerUnavailable,
				validation.Path{"runtimeIr", "nodes", index, "runtimeHandler"}, node.ID, ""))
		} else if node.Type == constants.SetVariableNodeType {
			if _, explicit := node.Config["operation"]; explicit {
				// T55 must integrate atomic evaluation before these operations can run.
				c.add(validation.NewDiagnostic(validation.CodeNodeRuntimeHandlerUnavailable,
					validation.Path{"runtimeIr", "nodes", index, "runtimeHandler"}, node.ID, ""))
			}
		}
		base := definition.MinimumRuntimeVersion
		if node.Type == constants.SetVariableNodeType {
			legacy, _, err := variableoperation.DecodeConfig(c.ctx, node.Config)
			comparison, valid := ir.CompareVersions(document.MinimumRuntimeVersion, constants.RuntimeIRVariableOperationsMinimumVersion)
			if err == nil && legacy != nil && !legacy.ExplicitOperation && valid && comparison < 0 {
				base = constants.RuntimeIRVariableAssignmentMinimumVersion
			}
		}
		required := node.MinimumRuntimeVersion(base)
		comparison, _ := ir.CompareVersions(required, minimum)
		if comparison > 0 {
			minimum = required
		}
		for _, capability := range definition.Capabilities {
			if !seen[capability] {
				seen[capability] = true
				capabilities = append(capabilities, capability)
			}
		}
	}
	if !allKnown {
		return
	}
	if derived, err := callapi.Derive(c.ctx, requests); err == nil && !callapi.EqualRequirements(derived, document.NetworkRequirements) {
		c.add(validation.NewDiagnostic(validation.CodeRuntimeIRCapabilitiesInvalid, validation.Path{"runtimeIr", "networkRequirements"}, "", ""))
	}
	if !slices.Equal(capabilities, document.RequiredCapabilities) {
		c.add(validation.NewDiagnostic(validation.CodeRuntimeIRCapabilitiesInvalid, validation.Path{"runtimeIr", "requiredCapabilities"}, "", ""))
	}
	if document.MinimumRuntimeVersion != minimum {
		c.add(validation.NewDiagnostic(validation.CodeRuntimeIRMinimumVersionInvalid, validation.Path{"runtimeIr", "minimumRuntimeVersion"}, "", ""))
	}
	comparison, valid := ir.CompareVersions(v.runtimeVersion, minimum)
	if !valid || comparison < 0 {
		c.add(validation.NewDiagnostic(validation.CodeRuntimeVersionUnsupported, validation.Path{"runtimeIr", "minimumRuntimeVersion"}, "", ""))
	}
}
