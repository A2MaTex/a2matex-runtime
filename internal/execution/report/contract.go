// Package report defines pure Save Report contracts shared by validation and persistence.
package report

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Path []any

type Field struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	InputKey string `json:"inputKey"`
}

type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type Config struct {
	Fields []Field `json:"fields"`
}

var inputKey = regexp.MustCompile(constants.WorkflowFieldNamePattern)

// DecodeColumns validates present stored schema bytes. SQL NULL is handled by the caller.
func DecodeColumns(ctx context.Context, raw json.RawMessage) ([]Column, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var fields []ir.Object
	if json.Unmarshal(raw, &fields) != nil || len(fields) < 1 || len(fields) > constants.ReportMaxFields {
		return nil, xerror.ErrReportInvalid
	}
	columns := make([]Column, 0, len(fields))
	names := make(map[string]bool, len(fields))
	for _, field := range fields {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name, valid := ir.DecodeScalarString(field["name"])
		kind, _ := ir.DecodeScalarString(field["type"])
		if len(field) != 2 || !valid || !validName(name) || names[name] || !validType(kind) {
			return nil, xerror.ErrReportInvalid
		}
		names[name] = true
		columns = append(columns, Column{Name: name, Type: kind})
	}
	return columns, nil
}

// DecodeConfig preserves raw string validation and never repairs authoring data.
func DecodeConfig(ctx context.Context, raw ir.Object) (*Config, []Path, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if raw["fields"] == nil {
		return nil, []Path{{"fields"}}, nil
	}
	if len(raw) != 1 {
		return nil, []Path{{}}, nil
	}
	var fields []ir.Object
	if json.Unmarshal(raw["fields"], &fields) != nil || len(fields) < 1 || len(fields) > constants.ReportMaxFields {
		return nil, []Path{{"fields"}}, nil
	}
	config := &Config{Fields: make([]Field, 0, len(fields))}
	var issues []Path
	names, keys := make(map[string]bool), make(map[string]bool)
	for index, rawField := range fields {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if rawField == nil {
			issues = append(issues, Path{"fields", index})
			continue
		}
		for key := range rawField {
			if key != "name" && key != "type" && key != "inputKey" {
				issues = append(issues, Path{"fields", index})
				break
			}
		}
		name, nameOK := ir.DecodeScalarString(rawField["name"])
		kind, _ := ir.DecodeScalarString(rawField["type"])
		key, _ := ir.DecodeScalarString(rawField["inputKey"])
		if !nameOK || !validName(name) || names[name] {
			issues = append(issues, Path{"fields", index, "name"})
		}
		if !validType(kind) {
			issues = append(issues, Path{"fields", index, "type"})
		}
		if !inputKey.MatchString(key) || keys[key] {
			issues = append(issues, Path{"fields", index, "inputKey"})
		}
		names[name], keys[key] = true, true
		config.Fields = append(config.Fields, Field{Name: name, Type: kind, InputKey: key})
	}
	if len(issues) != 0 {
		return nil, issues, nil
	}
	return config, nil, nil
}

func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= constants.ReportNameMaxCharacters &&
		strings.TrimFunc(name, trimSpace) == name && !strings.ContainsFunc(name, unicode.IsControl)
}

// ECMAScript trim excludes NEL but includes BOM; Go's unicode.IsSpace differs.
func trimSpace(r rune) bool {
	return r == '\uFEFF' || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' ||
		r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Zs, r)
}

func validType(kind string) bool {
	return kind == constants.ReportTypeString || kind == constants.ReportTypeNumber || kind == constants.ReportTypeBoolean
}

func AcceptsType(expected, actual string) bool {
	return expected == actual || (expected == constants.ReportTypeNumber && actual == "integer")
}

func (c *Config) Inputs() map[string]string {
	inputs := make(map[string]string, len(c.Fields))
	for _, field := range c.Fields {
		inputs[field.InputKey] = field.Type
	}
	return inputs
}

func (c *Config) Columns() []Column {
	columns := make([]Column, 0, len(c.Fields))
	for _, field := range c.Fields {
		columns = append(columns, Column{Name: field.Name, Type: field.Type})
	}
	return columns
}

// DocumentColumns derives the immutable schema from checked IR, without persisting it.
func DocumentColumns(ctx context.Context, document *ir.Document) ([]Column, error) {
	if document == nil {
		return nil, xerror.ErrReportInvalid
	}
	var columns []Column
	for _, node := range document.Nodes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if node.Type != constants.SaveReportNodeType {
			continue
		}
		config, issues, err := DecodeConfig(ctx, node.Config)
		if err != nil {
			return nil, err
		}
		if len(issues) != 0 {
			return nil, xerror.ErrReportInvalid
		}
		next := config.Columns()
		if columns == nil {
			columns = next
		} else if !slices.Equal(columns, next) {
			return nil, xerror.ErrReportInvalid
		}
	}
	return columns, ctx.Err()
}

func ValidValue(raw json.RawMessage, kind string) bool {
	_, valid := scalar(raw, kind)
	return valid
}

func scalar(raw json.RawMessage, kind string) (any, bool) {
	if kind == constants.ReportTypeString {
		return ir.DecodeScalarString(raw)
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	switch value := value.(type) {
	case bool:
		return value, kind == constants.ReportTypeBoolean
	case float64:
		valid := kind == constants.ReportTypeNumber && !math.IsNaN(value) && !math.IsInf(value, 0) &&
			(math.Trunc(value) != value || math.Abs(value) <= constants.MaxSafeInteger)
		return value, valid
	default:
		return nil, false
	}
}

// EncodeValues validates exact display-name keys and returns owned compact Go JSON.
func EncodeValues(ctx context.Context, columns []Column, values ir.Object) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(columns) < 1 || len(columns) > constants.ReportMaxFields || len(values) != len(columns) {
		return nil, xerror.ErrReportInvalid
	}
	object := make(map[string]any, len(columns))
	for _, column := range columns {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validName(column.Name) || !validType(column.Type) {
			return nil, xerror.ErrReportInvalid
		}
		if _, duplicate := object[column.Name]; duplicate {
			return nil, xerror.ErrReportInvalid
		}
		value, valid := scalar(values[column.Name], column.Type)
		if !valid {
			return nil, xerror.ErrReportInvalid
		}
		object[column.Name] = value
	}
	encoded, err := json.Marshal(object)
	if err != nil || len(encoded) > constants.ReportMaxBytes {
		return nil, xerror.ErrReportInvalid
	}
	return encoded, ctx.Err()
}

// LiteralBudgetValid uses only known valid literals; dynamic values get minimal placeholders.
func (c *Config) LiteralBudgetValid(ctx context.Context, bindings ir.Object, tag string) (bool, error) {
	values := make(ir.Object, len(c.Fields))
	for _, field := range c.Fields {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var binding ir.Object
		_ = json.Unmarshal(bindings[field.InputKey], &binding)
		var source string
		_ = json.Unmarshal(binding[tag], &source)
		value := binding["value"]
		if source != constants.InputSourceLiteral || !ValidValue(value, field.Type) {
			switch field.Type {
			case constants.ReportTypeString:
				value = json.RawMessage(`""`)
			case constants.ReportTypeNumber:
				value = json.RawMessage(`0`)
			case constants.ReportTypeBoolean:
				value = json.RawMessage(`true`)
			}
		}
		values[field.Name] = value
	}
	_, err := EncodeValues(ctx, c.Columns(), values)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil, nil
}
