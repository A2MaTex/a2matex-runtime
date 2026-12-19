// Package variableoperation defines Set Variable operations without execution state.
package variableoperation

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type Step struct {
	Operator string
	InputKey string
}

type Part struct{ InputKey string }
type Input struct {
	Key     string
	Numeric bool
}

type Config struct {
	Name              string
	Scope             constants.VariableScope
	Operation         string
	ExplicitOperation bool
	TargetType        string
	InitialInputKey   string
	Steps             []Step
	Parts             []Part
}

// Issue is a relative config path with no rejected data.
type Issue []any

// DecodeConfig preserves operation omission and returns no partially valid model.
func DecodeConfig(ctx context.Context, raw ir.Object) (*Config, []Issue, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c := &Config{Operation: constants.VariableOperationAssign}
	var issues []Issue
	read := func(key string) string {
		value, ok := ir.DecodeScalarString(raw[key])
		if !ok {
			issues = append(issues, Issue{key})
		}
		return value
	}
	c.Name = read("name")
	c.Scope = constants.VariableScope(read("scope"))
	_, c.ExplicitOperation = raw["operation"]
	if c.ExplicitOperation {
		c.Operation = read("operation")
	}
	allowed := []string{"name", "scope", "operation"}
	switch c.Operation {
	case constants.VariableOperationAssign:
	case constants.VariableOperationConvert:
		allowed = append(allowed, "targetType")
		c.TargetType = read("targetType")
	case constants.VariableOperationCalculate, constants.VariableOperationBuildText:
		field := "parts"
		if c.Operation == constants.VariableOperationCalculate {
			field = "steps"
			allowed = append(allowed, "initialInputKey")
			c.InitialInputKey = read("initialInputKey")
		}
		allowed = append(allowed, field)
		var rows []ir.Object
		if json.Unmarshal(raw[field], &rows) != nil || rows == nil || len(rows) > constants.RuntimeIRMaxFields {
			issues = append(issues, Issue{field})
		} else {
			for i, row := range rows {
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				key, ok := ir.DecodeScalarString(row["inputKey"])
				if !ok {
					issues = append(issues, Issue{field, i, "inputKey"})
				}
				rowKeys := []string{"inputKey"}
				if field == "steps" {
					operator, ok := ir.DecodeScalarString(row["operator"])
					if !ok {
						issues = append(issues, Issue{field, i, "operator"})
					}
					c.Steps = append(c.Steps, Step{Operator: operator, InputKey: key})
					rowKeys = append(rowKeys, "operator")
				} else {
					c.Parts = append(c.Parts, Part{InputKey: key})
				}
				for _, extra := range extraKeys(row, rowKeys) {
					issues = append(issues, Issue{field, i, extra})
				}
			}
		}
	default:
		issues = append(issues, Issue{"operation"})
	}
	for _, extra := range extraKeys(raw, allowed) {
		issues = append(issues, Issue{extra})
	}
	issues = append(issues, c.issues()...)
	if len(issues) != 0 {
		// Decode and semantic checks can identify the same missing field.
		seen := make(map[string]bool, len(issues))
		unique := make([]Issue, 0, len(issues))
		for _, issue := range issues {
			key, _ := json.Marshal(issue)
			if !seen[string(key)] {
				seen[string(key)] = true
				unique = append(unique, issue)
			}
		}
		return nil, unique, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return c, nil, nil
}

func extraKeys(raw ir.Object, allowed []string) []string {
	var extra []string
	for key := range raw {
		if !slices.Contains(allowed, key) {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	return extra
}

// Valid also protects callers from manually constructed or mutated models.
func (c *Config) Valid() bool {
	return c != nil && len(c.Steps) < constants.RuntimeIRMaxFields &&
		len(c.Parts) <= constants.RuntimeIRMaxFields && len(c.issues()) == 0
}

func (c *Config) issues() []Issue {
	var issues []Issue
	if !ir.ValidVariableName(c.Name) {
		issues = append(issues, Issue{"name"})
	}
	if c.Scope != constants.VariableScopeFlow && c.Scope != constants.VariableScopeRunGroup {
		issues = append(issues, Issue{"scope"})
	}
	if !c.ExplicitOperation && c.Operation != constants.VariableOperationAssign {
		issues = append(issues, Issue{"operation"})
	}
	switch c.Operation {
	case constants.VariableOperationAssign:
	case constants.VariableOperationConvert:
		if c.TargetType != constants.VariableTypeString && c.TargetType != constants.VariableTypeNumber && c.TargetType != constants.VariableTypeBoolean {
			issues = append(issues, Issue{"targetType"})
		}
	case constants.VariableOperationCalculate:
		if !ir.ValidFieldName(c.InitialInputKey) {
			issues = append(issues, Issue{"initialInputKey"})
		}
		if len(c.Steps) < 1 || len(c.Steps) >= constants.RuntimeIRMaxFields {
			issues = append(issues, Issue{"steps"})
		}
	case constants.VariableOperationBuildText:
		if len(c.Parts) < 1 || len(c.Parts) > constants.RuntimeIRMaxFields {
			issues = append(issues, Issue{"parts"})
		}
	default:
		issues = append(issues, Issue{"operation"})
	}
	if c.Operation != constants.VariableOperationConvert && c.TargetType != "" {
		issues = append(issues, Issue{"targetType"})
	}
	if c.Operation != constants.VariableOperationCalculate && (c.InitialInputKey != "" || len(c.Steps) != 0) {
		issues = append(issues, Issue{"steps"})
	}
	if c.Operation != constants.VariableOperationBuildText && len(c.Parts) != 0 {
		issues = append(issues, Issue{"parts"})
	}
	keys := make(map[string]bool)
	if c.Operation == constants.VariableOperationCalculate {
		keys[c.InitialInputKey] = true
	}
	checkKey := func(key string, path Issue) {
		if !ir.ValidFieldName(key) || keys[key] {
			issues = append(issues, path)
		}
		keys[key] = true
	}
	for i, step := range c.Steps {
		if step.Operator != constants.VariableOperatorAdd && step.Operator != constants.VariableOperatorSubtract && step.Operator != constants.VariableOperatorMultiply && step.Operator != constants.VariableOperatorDivide && step.Operator != constants.VariableOperatorRemainder {
			issues = append(issues, Issue{"steps", i, "operator"})
		}
		checkKey(step.InputKey, Issue{"steps", i, "inputKey"})
	}
	for i, part := range c.Parts {
		checkKey(part.InputKey, Issue{"parts", i, "inputKey"})
	}
	return issues
}

// Inputs returns an owned list in evaluation order.
func (c *Config) Inputs() []Input {
	switch c.Operation {
	case constants.VariableOperationCalculate:
		inputs := []Input{{Key: c.InitialInputKey, Numeric: true}}
		for _, step := range c.Steps {
			inputs = append(inputs, Input{Key: step.InputKey, Numeric: true})
		}
		return inputs
	case constants.VariableOperationBuildText:
		inputs := make([]Input, 0, len(c.Parts))
		for _, part := range c.Parts {
			inputs = append(inputs, Input{Key: part.InputKey})
		}
		return inputs
	default:
		return []Input{{Key: "value"}}
	}
}

func AcceptsType(actual string, numeric bool) bool {
	return actual == "number" || actual == "integer" || (!numeric && (actual == "string" || actual == "boolean"))
}

func ValidValue(raw json.RawMessage, numeric bool) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '"' {
		_, valid := ir.DecodeScalarString(raw)
		return !numeric && valid
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	case bool:
		return !numeric
	default:
		return false
	}
}
