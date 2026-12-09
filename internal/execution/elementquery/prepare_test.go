package elementquery

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestNewMatcherContracts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*Selection, map[string]json.RawMessage)
		invalid bool
	}{
		{"valid underscore keys", func(*Selection, map[string]json.RawMessage) {}, false},
		{"empty equality", func(_ *Selection, values map[string]json.RawMessage) { values["title_value"] = json.RawMessage(`""`) }, false},
		{"long Unicode", func(_ *Selection, values map[string]json.RawMessage) {
			values["title_value"], _ = json.Marshal(strings.Repeat("Việt 😀", 1025))
		}, false},
		{"NUL is not message policy", func(_ *Selection, values map[string]json.RawMessage) {
			values["title_value"] = json.RawMessage(`"\u0000"`)
		}, false},
		{"boolean", func(s *Selection, values map[string]json.RawMessage) {
			s.Conditions[0].Steps[0].Predicates[0].Attribute = constants.ElementEnabled
			values["title_value"] = json.RawMessage(`false`)
		}, false},
		{"wrong type", func(_ *Selection, values map[string]json.RawMessage) { values["title_value"] = json.RawMessage(`12`) }, true},
		{"unpaired surrogate", func(_ *Selection, values map[string]json.RawMessage) {
			values["title_value"] = json.RawMessage(`"\ud800"`)
		}, true},
		{"null boolean", func(s *Selection, values map[string]json.RawMessage) {
			s.Conditions[0].Steps[0].Predicates[0].Attribute = constants.ElementEnabled
			values["title_value"] = json.RawMessage(`null`)
		}, true},
		{"missing operand", func(_ *Selection, values map[string]json.RawMessage) { delete(values, "title_value") }, true},
		{"extra operand", func(_ *Selection, values map[string]json.RawMessage) { values["unused"] = json.RawMessage(`true`) }, true},
		{"duplicate key", func(s *Selection, _ map[string]json.RawMessage) { s.Item.Steps[0].Predicates[0].InputKey = "list_id" }, true},
		{"invalid key", func(s *Selection, _ map[string]json.RawMessage) { s.Item.Steps[0].Predicates[0].InputKey = "Bad" }, true},
		{"invalid resource ID", func(_ *Selection, values map[string]json.RawMessage) {
			values["list_id"] = json.RawMessage(`"not a resource id"`)
		}, true},
		{"empty resource ID", func(_ *Selection, values map[string]json.RawMessage) { values["list_id"] = json.RawMessage(`""`) }, false},
		{"empty substring", func(s *Selection, values map[string]json.RawMessage) {
			s.Conditions[0].Steps[0].Predicates[0].Operator = constants.ElementOperatorContains
			values["title_value"] = json.RawMessage(`""`)
		}, true},
		{"invalid operator", func(s *Selection, _ map[string]json.RawMessage) {
			s.Item.Steps[0].Predicates[0].Operator = constants.ElementOperatorContains
		}, true},
		{"unknown attribute", func(s *Selection, _ map[string]json.RawMessage) { s.Item.Steps[0].Predicates[0].Attribute = "price" }, true},
		{"invalid relation", func(s *Selection, _ map[string]json.RawMessage) { s.Item.Steps[0].Relation = "PARENT" }, true},
		{"container SELF", func(s *Selection, _ map[string]json.RawMessage) {
			s.Container.Steps[0].Relation = constants.ElementRelationSelf
		}, true},
		{"later SELF", func(s *Selection, _ map[string]json.RawMessage) {
			s.Conditions[0].Steps = append(s.Conditions[0].Steps, Step{Relation: constants.ElementRelationSelf})
		}, true},
		{"empty query", func(s *Selection, _ map[string]json.RawMessage) { s.Item = Query{} }, true},
		{"empty predicates", func(s *Selection, _ map[string]json.RawMessage) { s.Item.Steps[0].Predicates = nil }, true},
		{"missing conditions", func(s *Selection, _ map[string]json.RawMessage) { s.Conditions = nil }, true},
		{"missing QUERY target", func(s *Selection, _ map[string]json.RawMessage) { s.Target.Kind = constants.ElementTargetQuery }, true},
		{"SELF target query", func(s *Selection, _ map[string]json.RawMessage) { s.Target.Query = &Query{} }, true},
		{"unknown target", func(s *Selection, _ map[string]json.RawMessage) { s.Target.Kind = "FIRST" }, true},
		{"unknown policy", func(s *Selection, _ map[string]json.RawMessage) { s.MatchPolicy = "ALL" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := func(relation, attribute, key string) Query {
				return Query{Steps: []Step{{Relation: relation, Predicates: []Predicate{{Attribute: attribute, Operator: constants.ElementOperatorEqual, InputKey: key}}}}}
			}
			selection := Selection{
				Container:  query(constants.ElementRelationDescendant, constants.ElementResourceID, "list_id"),
				Item:       query(constants.ElementRelationChild, constants.ElementClassName, "item_class"),
				Conditions: []Query{query(constants.ElementRelationSelf, constants.ElementText, "title_value")},
				Target:     TargetSelection{Kind: constants.ElementTargetSelf}, MatchPolicy: constants.ElementMatchFirst,
			}
			values := map[string]json.RawMessage{"list_id": json.RawMessage(`"example:id/list"`), "item_class": json.RawMessage(`"Card"`), "title_value": json.RawMessage(`"Việt"`)}
			tc.change(&selection, values)
			matcher, err := NewMatcher(t.Context(), selection, values)
			if !tc.invalid {
				if err != nil || matcher == nil {
					t.Fatal(matcher, err)
				}
				return
			}
			var command xerror.CommandError
			if matcher != nil || !errors.As(err, &command) || command.Code != constants.CommandInputUnsupported || command.Retryable {
				t.Fatal(matcher, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if matcher, err := NewMatcher(ctx, Selection{}, nil); matcher != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(matcher, err)
	}
	if _, err := (&Matcher{}).Match(t.Context(), nil, image.Rect(0, 0, 100, 200)); err == nil {
		t.Fatal("zero matcher accepted")
	}
}
