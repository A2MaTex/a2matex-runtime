package ir

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// NodeMessages is static outcome policy, never a binding or handler output.
type NodeMessages struct {
	Success string `json:"success,omitempty"`
	Failure string `json:"failure,omitempty"`
}

// Canonical returns an owned policy, omitting disabled outcomes and empty objects.
func (m *NodeMessages) Canonical() *NodeMessages {
	if m == nil || (m.Success == "" && m.Failure == "") {
		return nil
	}
	copy := *m
	return &copy
}

// DecodeNodeMessages reports invalid field names; an empty name means the object.
// Missing raw input is optional. Present null and unknown keys are invalid.
func DecodeNodeMessages(raw json.RawMessage) (*NodeMessages, []string) {
	if raw == nil {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, []string{""}
	}
	var issues []string
	var policy NodeMessages
	for _, field := range []struct {
		name string
		text *string
	}{{"success", &policy.Success}, {"failure", &policy.Failure}} {
		if value, present := fields[field.name]; present {
			text, valid := DecodeNodeMessage(value)
			if !valid {
				issues = append(issues, field.name)
			} else {
				*field.text = text
			}
		}
	}
	for name := range fields {
		if name != "success" && name != "failure" {
			issues = append(issues, "") // Match Zod's containing-object unrecognized_keys issue.
			break
		}
	}
	if len(issues) != 0 {
		return nil, issues
	}
	return policy.Canonical(), nil
}

// ValidNodeMessage bounds decoded UTF-8, preserving literal whitespace and markup.
func ValidNodeMessage(text string) bool {
	return len(text) <= constants.MaxNodeMessageUTF8Bytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// DecodeNodeMessage checks escaped surrogates before encoding/json can replace them.
func DecodeNodeMessage(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || !utf8.Valid(raw) || !json.Valid(raw) {
		return "", false
	}
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue // Includes an escaped backslash followed by ordinary u-text.
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16) // json.Valid checked syntax.
		i += 4
		if code >= 0xDC00 && code <= 0xDFFF {
			return "", false
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return "", false
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return "", false
			}
			i += 6
		}
	}
	var text string
	if json.Unmarshal(raw, &text) != nil || !ValidNodeMessage(text) {
		return "", false
	}
	return text, true
}
