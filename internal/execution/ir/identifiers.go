package ir

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

var (
	fieldName = regexp.MustCompile(constants.WorkflowFieldNamePattern)
	variable  = regexp.MustCompile(constants.VariableNamePattern)
	code      = regexp.MustCompile(constants.RuntimeCodePattern)
	version   = regexp.MustCompile(constants.RuntimeVersionPattern)
)

// TrimIdentifier matches the Backend's ECMAScript String.trim whitespace rules.
func TrimIdentifier(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		return (unicode.IsSpace(r) && r != '\u0085') || r == '\uFEFF'
	})
}

// ValidIdentifier checks a canonical workflow ID. Decoders trim before checking.
func ValidIdentifier(value string) bool {
	if value == "" || !utf8.ValidString(value) || TrimIdentifier(value) != value {
		return false
	}
	length := 0
	for _, r := range value {
		length++
		if r > 0xffff {
			length++
		}
		if length > constants.WorkflowIdentifierMaxUTF16 {
			return false
		}
	}
	return true
}

func ValidFieldName(value string) bool    { return fieldName.MatchString(value) }
func ValidVariableName(value string) bool { return variable.MatchString(value) }
func ValidCode(value string) bool {
	return len(value) <= constants.RuntimeCodeMaxLength && code.MatchString(value)
}
func ValidVersion(value string) bool { return version.MatchString(value) }

// MinimumRuntimeVersion combines a trusted definition floor with node policy.
func (n Node) MinimumRuntimeVersion(definitionVersion string) string {
	minimum := definitionVersion
	if n.Type == constants.SetVariableNodeType {
		if _, explicit := n.Config["operation"]; explicit {
			if comparison, valid := CompareVersions(constants.RuntimeIRVariableOperationsMinimumVersion, minimum); valid && comparison > 0 {
				minimum = constants.RuntimeIRVariableOperationsMinimumVersion
			}
		}
	}
	if n.PostDelayMS > 0 {
		if comparison, valid := CompareVersions(constants.RuntimeIRPostDelayMinimumVersion, minimum); valid && comparison > 0 {
			minimum = constants.RuntimeIRPostDelayMinimumVersion
		}
	}
	if n.Messages != nil && (n.Messages.Success != "" || n.Messages.Failure != "") {
		if comparison, valid := CompareVersions(constants.RuntimeIRPublisherMessagesMinimumVersion, minimum); valid && comparison > 0 {
			minimum = constants.RuntimeIRPublisherMessagesMinimumVersion
		}
	}
	switch n.Type {
	case "android.tap", "android.long_press", "android.swipe", constants.ScreenshotNodeType:
		for _, raw := range n.Inputs {
			var binding struct {
				Source string `json:"source"`
			}
			if json.Unmarshal(raw, &binding) != nil {
				continue
			}
			switch binding.Source {
			case constants.InputSourceWorkflowInput, constants.InputSourceNodeOutput,
				constants.InputSourceFlowVariable, constants.InputSourceGlobalVariable:
				if comparison, valid := CompareVersions(constants.RuntimeIRDynamicTargetingMinimumVersion, minimum); valid && comparison > 0 {
					minimum = constants.RuntimeIRDynamicTargetingMinimumVersion
				}
			}
		}
	}
	return minimum
}

// CompareVersions compares strict release versions without overflowing numeric components.
func CompareVersions(left, right string) (int, bool) {
	if !ValidVersion(left) || !ValidVersion(right) {
		return 0, false
	}
	leftParts, rightParts := strings.Split(left, "."), strings.Split(right, ".")
	for index, part := range leftParts {
		other := rightParts[index]
		if len(part) < len(other) {
			return -1, true
		}
		if len(part) > len(other) {
			return 1, true
		}
		if result := strings.Compare(part, other); result != 0 {
			return result, true
		}
	}
	return 0, true
}
