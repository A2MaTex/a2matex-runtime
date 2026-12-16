package callapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ResolvedValues validates exact input coverage and owns scalar values for encoding.
func (c *Config) ResolvedValues(ctx context.Context, inputs ir.Object) (map[string]any, error) {
	fields := c.Inputs()
	if len(inputs) != len(fields) {
		return nil, inputFailure()
	}
	values := make(map[string]any, len(inputs))
	for name, field := range fields {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !ValidValue(inputs[name], field.Location) {
			return nil, inputFailure()
		}
		var value any
		if err := json.Unmarshal(inputs[name], &value); err != nil {
			return nil, inputFailure()
		}
		values[name] = value
	}
	return values, nil
}

func Text(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if number, ok := value.(float64); ok && number == 0 {
		return "0"
	}
	raw, _ := json.Marshal(value) // Only validated JSON scalars reach this encoder.
	return string(raw)
}

func EncodeRows(rows []Row, values map[string]any) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, url.QueryEscape(row.Name)+"="+url.QueryEscape(Text(values[row.InputKey])))
	}
	return strings.Join(parts, "&")
}

func (c *Config) Request(ctx context.Context, values map[string]any) (*http.Request, error) {
	segments := strings.Split(values["requestPath"].(string), "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	query := EncodeRows(c.Query, values)
	if c.Authorization.Type == "API_KEY" && c.Authorization.Placement == "QUERY" {
		if query != "" {
			query += "&"
		}
		query += url.QueryEscape(c.Authorization.Name) + "=" + url.QueryEscape(Text(values[c.Authorization.InputKey]))
	}
	target := c.Origin + strings.Join(segments, "/")
	if query != "" {
		target += "?" + query
	}
	if len(target) > constants.CallAPIMaxURLBytes {
		return nil, inputFailure()
	}
	r, err := http.NewRequestWithContext(ctx, c.Method, target, nil)
	if err != nil || "https://"+r.URL.Host != c.Origin {
		return nil, inputFailure()
	}
	for _, row := range c.Headers {
		r.Header.Set(row.Name, Text(values[row.InputKey]))
	}
	switch c.Authorization.Type {
	case "BEARER":
		r.Header.Set("Authorization", "Bearer "+Text(values[c.Authorization.InputKey]))
	case "API_KEY":
		if c.Authorization.Placement == "HEADER" {
			r.Header.Set(c.Authorization.Name, Text(values[c.Authorization.InputKey]))
		}
	}
	return r, nil
}

func (c *Config) JSONBody(values map[string]any) ([]byte, error) {
	value := cloneTemplate(c.template)
	for _, slot := range c.Body.Slots {
		keys, _ := pointerKeys(slot.Pointer)
		parent := value
		for _, key := range keys[:len(keys)-1] {
			switch object := parent.(type) {
			case map[string]any:
				parent = object[key]
			case []any:
				index, _ := strconv.Atoi(key)
				parent = object[index]
			}
		}
		last := keys[len(keys)-1]
		switch object := parent.(type) {
		case map[string]any:
			object[last] = values[slot.InputKey]
		case []any:
			index, _ := strconv.Atoi(last)
			object[index] = values[slot.InputKey]
		}
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > constants.CallAPIMaxTextBodyBytes {
		return nil, inputFailure()
	}
	return raw, nil
}

func inputFailure() error {
	return xerror.WithOperation("encode_http_request", xerror.CommandError{Code: constants.CommandInputUnsupported, Message: constants.HTTPInputUnsupportedMessage})
}
