package elementquery

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// Path identifies a rejected config field without including its value.
type Path []any

type Config struct {
	Selection
	Search   Search               `json:"search"`
	Operands map[string]Predicate `json:"-"`
}

type Search struct {
	Direction       string       `json:"direction"`
	MaxScrolls      int64        `json:"maxScrolls"`
	SearchTimeoutMS int64        `json:"searchTimeoutMs"`
	DistancePercent int64        `json:"distancePercent"`
	DurationMS      int64        `json:"durationMs"`
	SettleMS        int64        `json:"settleMs"`
	GestureArea     *GestureArea `json:"gestureArea,omitempty"`
}

type GestureArea struct {
	StartXPercent int64 `json:"startXPercent"`
	StartYPercent int64 `json:"startYPercent"`
	EndXPercent   int64 `json:"endXPercent"`
	EndYPercent   int64 `json:"endYPercent"`
}

// DecodeConfig validates the strict wire shape and shares selection semantics with NewMatcher.
func DecodeConfig(ctx context.Context, raw ir.Object) (Config, []Path, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, nil, err
	}
	d := configDecoder{}
	d.keys(raw, nil, []string{"container", "item", "conditions", "target", "matchPolicy", "search"}, nil)
	c := Config{}
	c.Container = d.query(raw["container"], Path{"container"})
	c.Item = d.query(raw["item"], Path{"item"})
	for i, value := range d.array(raw["conditions"], Path{"conditions"}) {
		if err := ctx.Err(); err != nil {
			return Config{}, nil, err
		}
		c.Conditions = append(c.Conditions, d.query(value, Path{"conditions", i}))
	}
	target := d.object(raw["target"], Path{"target"}, []string{"kind"}, []string{"query"})
	c.Target.Kind = d.text(target["kind"], Path{"target", "kind"})
	if value, present := target["query"]; present {
		query := d.query(value, Path{"target", "query"})
		c.Target.Query = &query
	}
	c.MatchPolicy = d.text(raw["matchPolicy"], Path{"matchPolicy"})
	p := Path{"search"}
	search := d.object(raw["search"], p,
		[]string{"direction", "maxScrolls", "searchTimeoutMs", "distancePercent", "durationMs", "settleMs"}, []string{"gestureArea"})
	c.Search = Search{
		Direction:       d.text(search["direction"], fieldPath(p, "direction")),
		MaxScrolls:      d.integer(search["maxScrolls"], fieldPath(p, "maxScrolls"), 0, constants.MaxSafeInteger),
		SearchTimeoutMS: d.integer(search["searchTimeoutMs"], fieldPath(p, "searchTimeoutMs"), 1, constants.MaxSafeInteger),
		DistancePercent: d.integer(search["distancePercent"], fieldPath(p, "distancePercent"), 1, constants.MaxAndroidScreenPercent),
		DurationMS:      d.integer(search["durationMs"], fieldPath(p, "durationMs"), 1, constants.MaxAndroidSwipeDurationMS),
		SettleMS:        d.integer(search["settleMs"], fieldPath(p, "settleMs"), 0, constants.MaxSafeInteger),
	}
	if !slices.Contains([]string{constants.ElementDirectionDown, constants.ElementDirectionUp, constants.ElementDirectionLeft, constants.ElementDirectionRight}, c.Search.Direction) {
		d.add(fieldPath(p, "direction"))
	}
	if value, present := search["gestureArea"]; present {
		p := fieldPath(p, "gestureArea")
		a := d.object(value, p, []string{"startXPercent", "startYPercent", "endXPercent", "endYPercent"}, nil)
		c.Search.GestureArea = &GestureArea{
			StartXPercent: d.integer(a["startXPercent"], fieldPath(p, "startXPercent"), 0, constants.MaxAndroidScreenPercent),
			StartYPercent: d.integer(a["startYPercent"], fieldPath(p, "startYPercent"), 0, constants.MaxAndroidScreenPercent),
			EndXPercent:   d.integer(a["endXPercent"], fieldPath(p, "endXPercent"), 0, constants.MaxAndroidScreenPercent),
			EndYPercent:   d.integer(a["endYPercent"], fieldPath(p, "endYPercent"), 0, constants.MaxAndroidScreenPercent),
		}
		if c.Search.GestureArea.StartXPercent >= c.Search.GestureArea.EndXPercent {
			d.add(fieldPath(p, "endXPercent"))
		}
		if c.Search.GestureArea.StartYPercent >= c.Search.GestureArea.EndYPercent {
			d.add(fieldPath(p, "endYPercent"))
		}
	}
	if len(d.issues) == 0 {
		var issues []Path
		var err error
		c.Operands, issues, err = selectionPredicates(ctx, c.Selection)
		if err != nil {
			return Config{}, nil, err
		}
		d.issues = append(d.issues, issues...)
	}
	if err := ctx.Err(); err != nil {
		return Config{}, nil, err
	}
	if len(d.issues) > 0 {
		return Config{}, d.issues, nil
	}
	return c, nil, nil
}

type configDecoder struct{ issues []Path }

func fieldPath(path Path, parts ...any) Path { return append(slices.Clone(path), parts...) }
func (d *configDecoder) add(path Path) {
	for _, existing := range d.issues {
		if slices.Equal(existing, path) {
			return
		}
	}
	d.issues = append(d.issues, path)
}
func (d *configDecoder) keys(value ir.Object, path Path, required, optional []string) {
	for _, key := range required {
		if _, present := value[key]; !present {
			d.add(fieldPath(path, key))
		}
	}
	for key := range value {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			d.add(path)
		}
	}
}
func (d *configDecoder) object(raw json.RawMessage, path Path, required, optional []string) ir.Object {
	var value ir.Object
	if json.Unmarshal(raw, &value) != nil || value == nil {
		d.add(path)
		return nil
	}
	d.keys(value, path, required, optional)
	return value
}
func (d *configDecoder) array(raw json.RawMessage, path Path) []json.RawMessage {
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) != nil || len(values) == 0 {
		d.add(path)
	}
	return values
}
func (d *configDecoder) text(raw json.RawMessage, path Path) string {
	value, ok := ir.DecodeScalarString(raw)
	if !ok {
		d.add(path)
	}
	return value
}
func (d *configDecoder) integer(raw json.RawMessage, path Path, minimum, maximum int64) int64 {
	value, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64)
	if !json.Valid(raw) || err != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value || value < float64(minimum) || value > float64(maximum) {
		d.add(path)
		return 0
	}
	return int64(value)
}
func (d *configDecoder) query(raw json.RawMessage, path Path) Query {
	object := d.object(raw, path, []string{"steps"}, nil)
	query := Query{}
	for i, raw := range d.array(object["steps"], fieldPath(path, "steps")) {
		p := fieldPath(path, "steps", i)
		object := d.object(raw, p, []string{"relation", "predicates"}, nil)
		step := Step{Relation: d.text(object["relation"], fieldPath(p, "relation"))}
		for j, raw := range d.array(object["predicates"], fieldPath(p, "predicates")) {
			p := fieldPath(p, "predicates", j)
			object := d.object(raw, p, []string{"attribute", "operator", "inputKey"}, nil)
			step.Predicates = append(step.Predicates, Predicate{
				Attribute: d.text(object["attribute"], fieldPath(p, "attribute")),
				Operator:  d.text(object["operator"], fieldPath(p, "operator")),
				InputKey:  d.text(object["inputKey"], fieldPath(p, "inputKey")),
			})
		}
		query.Steps = append(query.Steps, step)
	}
	return query
}

func selectionPredicates(ctx context.Context, selection Selection) (map[string]Predicate, []Path, error) {
	d := configDecoder{}
	queries := []struct {
		query Query
		path  Path
		self  bool
	}{
		{selection.Container, Path{"container"}, false}, {selection.Item, Path{"item"}, false},
	}
	if len(selection.Conditions) == 0 {
		d.add(Path{"conditions"})
	}
	for i, q := range selection.Conditions {
		queries = append(queries, struct {
			query Query
			path  Path
			self  bool
		}{q, Path{"conditions", i}, true})
	}
	switch selection.Target.Kind {
	case constants.ElementTargetSelf:
		if selection.Target.Query != nil {
			d.add(Path{"target", "query"})
		}
	case constants.ElementTargetQuery:
		if selection.Target.Query == nil {
			d.add(Path{"target", "query"})
		}
	default:
		d.add(Path{"target", "kind"})
	}
	if selection.Target.Query != nil {
		queries = append(queries, struct {
			query Query
			path  Path
			self  bool
		}{*selection.Target.Query, Path{"target", "query"}, false})
	}
	if selection.MatchPolicy != constants.ElementMatchFirst && selection.MatchPolicy != constants.ElementMatchRequireUnique {
		d.add(Path{"matchPolicy"})
	}
	predicates := make(map[string]Predicate)
	for _, q := range queries {
		if len(q.query.Steps) == 0 {
			d.add(q.path)
		}
		for i, step := range q.query.Steps {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			p := fieldPath(q.path, "steps", i)
			if step.Relation != constants.ElementRelationChild && step.Relation != constants.ElementRelationDescendant && !(q.self && i == 0 && step.Relation == constants.ElementRelationSelf) {
				d.add(fieldPath(p, "relation"))
			}
			if len(step.Predicates) == 0 {
				d.add(fieldPath(p, "predicates"))
			}
			for j, predicate := range step.Predicates {
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				p := fieldPath(p, "predicates", j)
				_, duplicate := predicates[predicate.InputKey]
				if !operandName.MatchString(predicate.InputKey) || duplicate {
					d.add(fieldPath(p, "inputKey"))
				}
				predicates[predicate.InputKey] = predicate
				if PredicateType(predicate) == "" {
					d.add(fieldPath(p, "attribute"))
					continue
				}
				if !validOperator(predicate) {
					d.add(fieldPath(p, "operator"))
				}
			}
		}
	}
	return predicates, d.issues, nil
}

// PredicateType is the scalar contract shared by admission and resolved operands.
func PredicateType(p Predicate) string {
	switch p.Attribute {
	case constants.ElementResourceID, constants.ElementClassName, constants.ElementPackageName, constants.ElementText, constants.ElementContentDescription:
		return "string"
	case constants.ElementEnabled, constants.ElementClickable, constants.ElementLongClickable, constants.ElementCheckable, constants.ElementChecked, constants.ElementSelected, constants.ElementScrollable:
		return "boolean"
	}
	return ""
}
func validOperator(p Predicate) bool {
	if p.Operator == constants.ElementOperatorEqual {
		return true
	}
	return (p.Attribute == constants.ElementText || p.Attribute == constants.ElementContentDescription) && slices.Contains([]string{constants.ElementOperatorContains, constants.ElementOperatorStartsWith, constants.ElementOperatorEndsWith}, p.Operator)
}

// ValidOperand applies the same strict scalar checks as matcher preparation.
func ValidOperand(p Predicate, raw json.RawMessage) bool {
	_, err := preparePredicate(p, raw)
	return err == nil
}

// OperandKeys keeps instance-derived diagnostics deterministic.
func (c Config) OperandKeys() []string {
	keys := make([]string, 0, len(c.Operands))
	for key := range c.Operands {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
