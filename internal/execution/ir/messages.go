package ir

import (
	"encoding/json"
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

// DecodeNodeMessage applies message policy after strict scalar-string decoding.
func DecodeNodeMessage(raw json.RawMessage) (string, bool) {
	text, valid := DecodeScalarString(raw)
	if !valid || !ValidNodeMessage(text) {
		return "", false
	}
	return text, true
}
