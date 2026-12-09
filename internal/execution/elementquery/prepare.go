package elementquery

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type preparedPredicate struct {
	attribute, operator, text string
	isBoolean, boolean        bool
}
type preparedStep struct {
	relation   string
	predicates []preparedPredicate
}
type preparedQuery []preparedStep

// Matcher owns resolved predicates and can be reused with independent immutable views.
type Matcher struct {
	container, item, target preparedQuery
	conditions              []preparedQuery
	policy                  string
}

var operandName = regexp.MustCompile(constants.ElementOperandNamePattern)
var resourceID = regexp.MustCompile(constants.AndroidSelectorIDPattern)

// NewMatcher validates and owns selection operands; it performs no device access.
func NewMatcher(ctx context.Context, selection Selection, operands map[string]json.RawMessage) (*Matcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("prepare_element_query", err)
	}
	if len(selection.Conditions) == 0 || (selection.MatchPolicy != constants.ElementMatchFirst && selection.MatchPolicy != constants.ElementMatchRequireUnique) {
		return nil, invalidSelection()
	}
	used := make(map[string]bool)
	m := &Matcher{policy: selection.MatchPolicy}
	var err error
	if m.container, err = prepareQuery(ctx, selection.Container, false, operands, used); err != nil {
		return nil, err
	}
	if m.item, err = prepareQuery(ctx, selection.Item, false, operands, used); err != nil {
		return nil, err
	}
	for _, condition := range selection.Conditions {
		query, err := prepareQuery(ctx, condition, true, operands, used)
		if err != nil {
			return nil, err
		}
		m.conditions = append(m.conditions, query)
	}
	switch selection.Target.Kind {
	case constants.ElementTargetSelf:
		if selection.Target.Query != nil {
			return nil, invalidSelection()
		}
	case constants.ElementTargetQuery:
		if selection.Target.Query == nil {
			return nil, invalidSelection()
		}
		if m.target, err = prepareQuery(ctx, *selection.Target.Query, false, operands, used); err != nil {
			return nil, err
		}
	default:
		return nil, invalidSelection()
	}
	if len(operands) != len(used) {
		return nil, invalidOperand()
	}
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("prepare_element_query", err)
	}
	return m, nil
}

func prepareQuery(ctx context.Context, query Query, allowSelf bool, operands map[string]json.RawMessage, used map[string]bool) (preparedQuery, error) {
	if len(query.Steps) == 0 {
		return nil, invalidSelection()
	}
	result := make(preparedQuery, 0, len(query.Steps))
	for index, step := range query.Steps {
		if err := ctx.Err(); err != nil {
			return nil, xerror.WithOperation("prepare_element_query", err)
		}
		switch step.Relation {
		case constants.ElementRelationChild, constants.ElementRelationDescendant:
		case constants.ElementRelationSelf:
			if !allowSelf || index != 0 {
				return nil, invalidSelection()
			}
		default:
			return nil, invalidSelection()
		}
		if len(step.Predicates) == 0 {
			return nil, invalidSelection()
		}
		prepared := preparedStep{relation: step.Relation}
		for _, predicate := range step.Predicates {
			if err := ctx.Err(); err != nil {
				return nil, xerror.WithOperation("prepare_element_query", err)
			}
			if !operandName.MatchString(predicate.InputKey) || used[predicate.InputKey] {
				return nil, invalidSelection()
			}
			used[predicate.InputKey] = true
			p, err := preparePredicate(predicate, operands[predicate.InputKey])
			if err != nil {
				return nil, err
			}
			prepared.predicates = append(prepared.predicates, p)
		}
		result = append(result, prepared)
	}
	return result, nil
}

func preparePredicate(predicate Predicate, raw json.RawMessage) (preparedPredicate, error) {
	p := preparedPredicate{attribute: predicate.Attribute, operator: predicate.Operator}
	textOperations := false
	switch predicate.Attribute {
	case constants.ElementResourceID, constants.ElementClassName, constants.ElementPackageName:
	case constants.ElementText, constants.ElementContentDescription:
		textOperations = true
	case constants.ElementEnabled, constants.ElementClickable, constants.ElementLongClickable,
		constants.ElementCheckable, constants.ElementChecked, constants.ElementSelected, constants.ElementScrollable:
		p.isBoolean = true
	default:
		return preparedPredicate{}, invalidSelection()
	}
	if predicate.Operator != constants.ElementOperatorEqual {
		if !textOperations {
			return preparedPredicate{}, invalidSelection()
		}
		switch predicate.Operator {
		case constants.ElementOperatorContains, constants.ElementOperatorStartsWith, constants.ElementOperatorEndsWith:
		default:
			return preparedPredicate{}, invalidSelection()
		}
	}
	if p.isBoolean {
		var value *bool
		if json.Unmarshal(raw, &value) != nil || value == nil {
			return preparedPredicate{}, invalidOperand()
		}
		p.boolean = *value
	} else {
		value, valid := ir.DecodeScalarString(raw)
		if !valid || (predicate.Operator != constants.ElementOperatorEqual && value == "") ||
			(predicate.Attribute == constants.ElementResourceID && value != "" && !resourceID.MatchString(value)) {
			return preparedPredicate{}, invalidOperand()
		}
		p.text = value
	}
	return p, nil
}

func invalidSelection() error {
	return queryError("prepare_element_query", "selection_invalid", constants.CommandInputUnsupported, "Android element selection does not match its contract")
}
func invalidOperand() error {
	return queryError("prepare_element_query", "operand_invalid", constants.CommandInputUnsupported, "Android element selection operands do not match their contracts")
}
func queryError(operation, reason, code, message string) error {
	return &xerror.OperationError{Operation: operation, Detail: reason, Err: xerror.CommandError{Code: code, Message: message}}
}
