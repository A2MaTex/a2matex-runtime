package callapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

const validConfig = `{"method":"POST","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"NONE"},"body":{"type":"NONE"},"responseMode":"REQUIRE_2XX"}`

func TestContractBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"baseline", validConfig, true},
		{"unknown field", strings.Replace(validConfig, `"method":`, `"extra":1,"method":`, 1), false},
		{"null rows", strings.Replace(validConfig, `"query":[]`, `"query":null`, 1), false},
		{"inactive auth", strings.Replace(validConfig, `"authorization":{"type":"NONE"}`, `"authorization":{"type":"NONE","inputKey":"token"}`, 1), false},
		{"surrogate", strings.Replace(validConfig, `"query":[]`, `"query":[{"name":"\ud800","inputKey":"q"}]`, 1), false},
		{"valid Unicode", strings.Replace(validConfig, `"query":[]`, `"query":[{"name":"tiếng 📷","inputKey":"q"}]`, 1), true},
		{"deep template", strings.Replace(validConfig, `"body":{"type":"NONE"}`, `"body":{"type":"JSON","template":`+strings.Repeat(`[`, constants.CallAPIMaxJSONDepth+1)+`0`+strings.Repeat(`]`, constants.CallAPIMaxJSONDepth+1)+`,"slots":[]}`, 1), false},
		{"oversized template", strings.Replace(validConfig, `"body":{"type":"NONE"}`, `"body":{"type":"JSON","template":"`+strings.Repeat("x", constants.CallAPIMaxConfigBytes)+`","slots":[]}`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, issues := Decode(t.Context(), json.RawMessage(tc.raw))
			if (c != nil && len(issues) == 0) != tc.valid {
				t.Fatalf("valid=%v issues=%v", c != nil, issues)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if c, _ := Decode(ctx, []byte(validConfig)); c != nil {
		t.Fatal("cancelled decode accepted")
	}
	for _, tc := range []struct {
		raw, loc string
		valid    bool
	}{
		{`"/my file%"`, "path", true}, {`"//host"`, "path", false}, {`"a\r\nb"`, "header", false}, {`"a\tb"`, "header", true}, {`"a b"`, "bearer", false}, {`2.5`, "query", true}, {`true`, "json", true}, {`true`, "artifact", false}, {`null`, "json", false}, {`9007199254740992`, "json", false}, {`"\ud800"`, "json", false},
	} {
		if ValidValue([]byte(tc.raw), tc.loc) != tc.valid {
			t.Errorf("value %s/%s", tc.raw, tc.loc)
		}
	}
}
func TestOriginAndRequirementsStrictness(t *testing.T) {
	for _, tc := range []struct {
		origin string
		valid  bool
	}{{"https://api.example.com", true}, {"https://127.0.0.1", true}, {"https://[::1]", true}, {"https://[::ffff:7f00:1]", true}, {"https://foo!bar", true}, {"https://API.example.com", false}, {"https://example.com/", false}, {"https://example.com:443", false}, {"https://example.com:0", false}, {"https://127.1", false}, {"https://user@example.com", false}, {"https://example.com#", false}} {
		if ValidOrigin(tc.origin) != tc.valid {
			t.Errorf("origin %s", tc.origin)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"schemaVersion":2,"destinations":[]}`, `{"schemaVersion":1,"destinations":[]}`, `{"schemaVersion":1,"destinations":[{"origin":"https://example.com","uploadsArtifacts":null}]}`, `{"schemaVersion":1,"destinations":[{"origin":"https://z.example.com","uploadsArtifacts":false},{"origin":"https://a.example.com","uploadsArtifacts":true}]}`} {
		if _, err := DecodeRequirements(t.Context(), []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	raw := []byte(`{"schemaVersion":1,"destinations":[{"origin":"https://example.com","uploadsArtifacts":false}]}`)
	r, err := DecodeRequirements(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	copy := CloneRequirements(r)
	copy.Destinations[0].Origin = "https://other.example.com"
	if EqualRequirements(r, copy) {
		t.Fatal("aliased copy")
	}
}

func TestJSONEncodingAndLiteralBudgets(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`"<>&"`, `"\u003c\u003e\u0026"`}, {`"\u2028\u2029"`, `"\u2028\u2029"`},
		{`"\\u2028"`, `"\\u2028"`}, {`-0`, `-0`}, {`0.000001`, `0.000001`}, {`0.0000001`, `1e-7`},
	} {
		var v any
		if err := json.Unmarshal([]byte(tc.raw), &v); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(v)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s => %s, want %s (error: %v)", tc.raw, got, tc.want, err)
		}
	}
	c, issues := Decode(t.Context(), []byte(validConfig))
	if c == nil {
		t.Fatal(issues)
	}
	binding := func(value string) ir.Object {
		v, _ := json.Marshal(value)
		return ir.Object{"requestPath": json.RawMessage(`{"kind":"LITERAL","value":` + string(v) + `}`)}
	}
	if !c.LiteralBudgetsValid(binding("/hello space%"), "kind") {
		t.Fatal("ordinary encoded path rejected")
	}
	if c.LiteralBudgetsValid(binding("/"+strings.Repeat("📷", constants.CallAPIMaxURLBytes/4)), "kind") {
		t.Fatal("expanded URL bound ignored")
	}

	jsonConfig := strings.Replace(validConfig, `"body":{"type":"NONE"}`, `"body":{"type":"JSON","template":{"nested":{"value":null},"__proto__":{"value":null},"zero":-0},"slots":[{"pointer":"/nested/value","inputKey":"first"},{"pointer":"/__proto__/value","inputKey":"second"}]}`, 1)
	parsed, issues := Decode(t.Context(), []byte(jsonConfig))
	if parsed == nil {
		t.Fatal(issues)
	}
	original, _ := json.Marshal(parsed.template)
	values := binding("/test")
	values["first"] = json.RawMessage(`{"kind":"LITERAL","value":"first value"}`)
	values["second"] = json.RawMessage(`{"kind":"LITERAL","value":true}`)
	for range 2 {
		if !parsed.LiteralBudgetsValid(values, "kind") {
			t.Fatal("valid JSON budget rejected")
		}
	}
	values["first"], _ = json.Marshal(map[string]any{"kind": "LITERAL", "value": strings.Repeat("x", constants.CallAPIMaxTextBodyBytes)})
	if parsed.LiteralBudgetsValid(values, "kind") {
		t.Fatal("oversized substituted body accepted")
	}
	current, _ := json.Marshal(parsed.template)
	if string(current) != string(original) {
		t.Fatal("literal substitution mutated the reusable template")
	}

	// Shared boundary probes with Backend: escaping, ordered duplicate query/form
	// rows and native path punctuation must count exactly like the future wire bytes.
	urlConfig := strings.Replace(validConfig, `"query":[]`, `"query":[{"name":"a","inputKey":"first"},{"name":"a","inputKey":"second"}]`, 1)
	urlRequest, issues := Decode(t.Context(), []byte(urlConfig))
	if urlRequest == nil {
		t.Fatal(issues)
	}
	const encodedSuffix = "$&+:=@%21%27%28%29%2A~%20%25ti%E1%BA%BFng?a=%2A~+&a=%C4%91"
	padding := constants.CallAPIMaxURLBytes - len(urlRequest.Origin) - len("/") - len(encodedSuffix)
	for _, extra := range []int{0, 1} {
		values := binding("/" + strings.Repeat("x", padding+extra) + "$&+:=@!'()*~ %tiếng")
		values["first"] = json.RawMessage(`{"kind":"LITERAL","value":"*~ "}`)
		values["second"] = json.RawMessage(`{"kind":"LITERAL","value":"đ"}`)
		if urlRequest.LiteralBudgetsValid(values, "kind") != (extra == 0) {
			t.Fatalf("encoded URL boundary: extra=%d", extra)
		}
	}
	formConfig := strings.Replace(validConfig, `"body":{"type":"NONE"}`, `"body":{"type":"FORM","fields":[{"name":"a","inputKey":"first"},{"name":"a","inputKey":"second"}]}`, 1)
	form, issues := Decode(t.Context(), []byte(formConfig))
	if form == nil {
		t.Fatal(issues)
	}
	for _, extra := range []int{0, 1} {
		values := binding("/")
		values["first"], _ = json.Marshal(map[string]any{"kind": "LITERAL", "value": strings.Repeat("x", constants.CallAPIMaxTextBodyBytes-len("a=%2A~+&a=%C4%91")+extra) + "*~ "})
		values["second"] = json.RawMessage(`{"kind":"LITERAL","value":"đ"}`)
		if form.LiteralBudgetsValid(values, "kind") != (extra == 0) {
			t.Fatalf("encoded form boundary: extra=%d", extra)
		}
	}
	for _, value := range []string{"<>&\u2028\u2029", "tiếng 📷"} {
		encoded, _ := json.Marshal(value)
		for _, extra := range []int{0, 1} {
			values := binding("/")
			// Account for the two-object template above and the second boolean slot.
			size := len(`{"__proto__":{"value":true},"nested":{"value":},"zero":-0}`) + len(encoded)
			values["first"], _ = json.Marshal(map[string]any{"kind": "LITERAL", "value": strings.Repeat("x", constants.CallAPIMaxTextBodyBytes-size+extra) + value})
			values["second"] = json.RawMessage(`{"kind":"LITERAL","value":true}`)
			if parsed.LiteralBudgetsValid(values, "kind") != (extra == 0) {
				t.Fatalf("encoded JSON boundary: extra=%d", extra)
			}
		}
	}
}
