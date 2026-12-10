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
	predicates, issues, err := selectionPredicates(ctx, selection)
	if err != nil {
		return nil, xerror.WithOperation("prepare_element_query", err)
	}
	if len(issues) > 0 {
		return nil, invalidSelection()
	}
	m := &Matcher{policy: selection.MatchPolicy}
	if m.container, err = prepareQuery(ctx, selection.Container, operands); err != nil {
		return nil, err
	}
	if m.item, err = prepareQuery(ctx, selection.Item, operands); err != nil {
		return nil, err
	}
	for _, condition := range selection.Conditions {
		query, err := prepareQuery(ctx, condition, operands)
		if err != nil {
			return nil, err
		}
		m.conditions = append(m.conditions, query)
	}
	if selection.Target.Query != nil {
		if m.target, err = prepareQuery(ctx, *selection.Target.Query, operands); err != nil {
			return nil, err
		}
	}
	if len(operands) != len(predicates) {
		return nil, invalidOperand()
	}
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("prepare_element_query", err)
	}
	return m, nil
}

func prepareQuery(ctx context.Context, query Query, operands map[string]json.RawMessage) (preparedQuery, error) {
	if len(query.Steps) == 0 {
		return nil, invalidSelection()
	}
	result := make(preparedQuery, 0, len(query.Steps))
	for _, step := range query.Steps {
		if err := ctx.Err(); err != nil {
			return nil, xerror.WithOperation("prepare_element_query", err)
		}
		prepared := preparedStep{relation: step.Relation}
		for _, predicate := range step.Predicates {
			if err := ctx.Err(); err != nil {
				return nil, xerror.WithOperation("prepare_element_query", err)
			}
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
	if PredicateType(predicate) == "" || !validOperator(predicate) {
		return preparedPredicate{}, invalidSelection()
	}
	p.isBoolean = PredicateType(predicate) == "boolean"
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
