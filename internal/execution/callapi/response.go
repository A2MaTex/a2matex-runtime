package callapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type ResponseField struct {
	Name         string          `json:"name"`
	Pointer      string          `json:"pointer"`
	Type         string          `json:"type"`
	Required     bool            `json:"required"`
	DefaultValue json.RawMessage `json:"defaultValue,omitempty"`
}

func BaseOutput(name string) bool {
	return slices.Contains([]string{"statusCode", "httpOk", "responseText", "responseTruncated", "uploadedBytes"}, name)
}

func (c *Config) validateResponseFields(raw json.RawMessage) []any {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || rows == nil || len(rows)+constants.CallAPIBaseOutputCount > constants.RuntimeIRMaxFields {
		return []any{"responseFields"}
	}
	seen := make(map[string]bool, len(rows))
	for i, field := range c.ResponseFields {
		keys := []string{"name", "pointer", "type", "required"}
		if field.DefaultValue != nil {
			keys = append(keys, "defaultValue")
		}
		var required bool
		var row ir.Object
		_ = json.Unmarshal(rows[i], &row)
		_, pointerOK := pointerKeys(field.Pointer)
		path := []any{"responseFields", i}
		if !exact(rows[i], keys...) {
			return path
		}
		if json.Unmarshal(row["required"], &required) != nil || bytes.Equal(row["required"], []byte("null")) {
			return append(path, "required")
		}
		if !ir.ValidFieldName(field.Name) || BaseOutput(field.Name) || seen[field.Name] {
			return append(path, "name")
		}
		if !pointerOK {
			return append(path, "pointer")
		}
		if !slices.Contains([]string{"string", "integer", "number", "boolean"}, field.Type) {
			return append(path, "type")
		}
		if (field.Required && field.DefaultValue != nil) || (!field.Required && !ResponseValueValid(field.DefaultValue, field.Type)) {
			return append(path, "defaultValue")
		}
		seen[field.Name] = true
	}
	return nil
}

// ResponseValueValid checks a scalar without admitting null or implicit conversions.
func ResponseValueValid(raw json.RawMessage, kind string) bool {
	if !ValidValue(raw, "json") {
		return false
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch kind {
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "number":
		_, ok := value.(float64)
		return ok
	case "integer":
		n, ok := value.(float64)
		return ok && math.Trunc(n) == n
	default:
		return false
	}
}

// ValidResponseOutputs requires every configured field, including defaulted fields.
func (c *Config) ValidResponseOutputs(output ir.Object) bool {
	if c == nil || len(output) != constants.CallAPIBaseOutputCount+len(c.ResponseFields) {
		return false
	}
	for _, field := range c.ResponseFields {
		if !ResponseValueValid(output[field.Name], field.Type) {
			return false
		}
	}
	return true
}

// ExtractResponse parses a complete bounded JSON document once. It never returns partial values.
func (c *Config) ExtractResponse(ctx context.Context, raw json.RawMessage) (ir.Object, error) {
	fail := func() (ir.Object, error) {
		if err := ctx.Err(); err != nil {
			return nil, xerror.WithOperation("extract_http_response", err)
		}
		return nil, xerror.WithOperation("extract_http_response", xerror.CommandError{
			Code: constants.HTTPResponseExtractionFailed, Message: constants.HTTPResponseExtractionFailedMessage})
	}
	if ctx.Err() != nil || c == nil {
		return fail()
	}
	if len(c.ResponseFields) == 0 {
		return ir.Object{}, nil
	}
	if len(raw) > constants.CallAPIMaxResponseJSONBytes || !validJSONStrings(ctx, raw) {
		return fail()
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, ok := responseValue(ctx, d, 1)
	var trailing any
	if !ok || d.Decode(&trailing) != io.EOF {
		return fail()
	}
	result := make(ir.Object, len(c.ResponseFields))
	for _, field := range c.ResponseFields {
		keys, valid := pointerKeys(field.Pointer)
		if !valid {
			return fail()
		}
		selected, found, valid := responseLookup(value, keys)
		if !valid {
			return fail()
		}
		if !found || selected == nil {
			if field.Required || !ResponseValueValid(field.DefaultValue, field.Type) {
				return fail()
			}
			result[field.Name] = bytes.Clone(field.DefaultValue)
			continue
		}
		encoded, err := json.Marshal(selected)
		if err != nil || !ResponseValueValid(encoded, field.Type) {
			return fail()
		}
		result[field.Name] = encoded
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > constants.MaxEventBytes || ctx.Err() != nil {
		return fail()
	}
	return result, nil
}

// Check string encoding before Decoder can replace invalid surrogate sequences.
func validJSONStrings(ctx context.Context, raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if i%1024 == 0 && ctx.Err() != nil {
			return false
		}
		if raw[i] != '"' {
			continue
		}
		start := i
		i++
		for i < len(raw) && raw[i] != '"' {
			if raw[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(raw) {
			return false
		}
		if _, ok := ir.DecodeScalarString(raw[start : i+1]); !ok {
			return false
		}
	}
	return true
}

func responseValue(ctx context.Context, d *json.Decoder, depth int) (any, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	token, err := d.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := token.(json.Delim); ok {
		if depth > constants.CallAPIMaxJSONDepth {
			return nil, false
		}
		switch delim {
		case '{':
			object := map[string]any{}
			for d.More() {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok {
					return nil, false
				}
				if _, exists := object[name]; exists {
					return nil, false
				}
				value, ok := responseValue(ctx, d, depth+1)
				if !ok {
					return nil, false
				}
				object[name] = value
			}
			end, err := d.Token()
			return object, err == nil && end == json.Delim('}')
		case '[':
			array := []any{}
			for d.More() {
				value, ok := responseValue(ctx, d, depth+1)
				if !ok {
					return nil, false
				}
				array = append(array, value)
			}
			end, err := d.Token()
			return array, err == nil && end == json.Delim(']')
		default:
			return nil, false
		}
	}
	if number, ok := token.(json.Number); ok {
		n, err := number.Float64()
		return n, err == nil && !math.IsInf(n, 0) && math.Abs(n) <= constants.MaxSafeInteger
	}
	return token, true
}

func responseLookup(value any, keys []string) (any, bool, bool) {
	for _, key := range keys {
		switch object := value.(type) {
		case map[string]any:
			var found bool
			value, found = object[key]
			if !found {
				return nil, false, true
			}
		case []any:
			if !arrayIndex.MatchString(key) {
				return nil, false, false
			}
			index, err := strconv.Atoi(key)
			if err != nil || index >= len(object) {
				return nil, false, true
			}
			value = object[index]
		case nil:
			return nil, false, true
		default:
			return nil, false, false
		}
	}
	return value, true, true
}
