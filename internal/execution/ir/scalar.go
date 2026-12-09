package ir

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// DecodeScalarString rejects invalid UTF-8 and unpaired escaped surrogates without message policy.
func DecodeScalarString(raw json.RawMessage) (string, bool) {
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
	if json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}
