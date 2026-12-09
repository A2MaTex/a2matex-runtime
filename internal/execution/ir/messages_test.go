package ir

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMessageUnicodeAndCanonicalPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"ascii boundary", `"` + strings.Repeat("a", 1024) + `"`, true},
		{"ascii overflow", `"` + strings.Repeat("a", 1025) + `"`, false},
		{"emoji boundary", `"` + strings.Repeat("😀", 256) + `"`, true},
		{"emoji overflow", `"` + strings.Repeat("😀", 257) + `"`, false},
		{"Vietnamese boundary", `"` + strings.Repeat("ế", 341) + `a"`, true},
		{"Vietnamese overflow", `"` + strings.Repeat("ế", 342) + `"`, false},
		{"pair", `"\ud83d\ude00"`, true}, {"lone high", `"\ud800"`, false},
		{"lone low", `"\udfff"`, false}, {"wrong pair", `"\ud800\u0061"`, false},
		{"literal escape", `"\\ud800"`, true}, {"replacement character", `"�"`, true},
		{"nul", `"bad\u0000"`, false}, {"null", `null`, false},
		{"literal template", `"  ${value} {{value}} <b>literal</b>\n"`, true},
		{"empty", `""`, true}, {"invalid UTF-8", string([]byte{'"', 0xff, '"'}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, ok := DecodeNodeMessage(json.RawMessage(tc.raw))
			if ok != tc.valid {
				t.Fatalf("accepted=%v, expected=%v", ok, tc.valid)
			}
			if ok && !ValidNodeMessage(text) {
				t.Fatal("decoded text violates shared rule")
			}
		})
	}
	for _, raw := range []string{`null`, `[]`, `"text"`, `{"other":"hidden"}`, `{"success":false}`, `{"failure":null}`} {
		if _, issues := DecodeNodeMessages(json.RawMessage(raw)); len(issues) == 0 {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`{"success":"","failure":""}`)} {
		if policy, issues := DecodeNodeMessages(raw); policy != nil || len(issues) != 0 {
			t.Fatal(policy, issues)
		}
	}
	policy, issues := DecodeNodeMessages(json.RawMessage(`{"success":"","failure":"  failed\n"}`))
	if len(issues) != 0 || policy.Failure != "  failed\n" || policy.Success != "" {
		t.Fatal(policy, issues)
	}
	copy := policy.Canonical()
	copy.Failure = "changed"
	if policy.Failure != "  failed\n" {
		t.Fatal("canonical copy aliases source")
	}
}

func TestScalarStringDoesNotInheritMessagePolicy(t *testing.T) {
	for _, raw := range []string{`"` + strings.Repeat("ế", 1025) + `"`, `"\u0000"`} {
		if _, valid := DecodeScalarString(json.RawMessage(raw)); !valid {
			t.Fatal("scalar inherited message limits")
		}
		if _, valid := DecodeNodeMessage(json.RawMessage(raw)); valid {
			t.Fatal("message policy was removed")
		}
	}
	for _, raw := range []string{`"\ud800"`, `"\udfff"`, `"\ud800x"`, `"\ud800\u0061"`, string([]byte{'"', 0xff, '"'}), `null`, `false`, `123`} {
		if _, valid := DecodeScalarString(json.RawMessage(raw)); valid {
			t.Fatal("invalid scalar string accepted")
		}
	}
}
