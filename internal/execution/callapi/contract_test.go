package callapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

const validConfig = `{"method":"POST","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"NONE"},"body":{"type":"NONE"},"responseMode":"REQUIRE_2XX"}`

func TestResponseFieldsExtractionAndNullParents(t *testing.T) {
	raw := strings.TrimSuffix(validConfig, "}") + `,"responseFields":[` +
		`{"name":"productName","pointer":"/data/product/name","type":"string","required":false,"defaultValue":""},` +
		`{"name":"errorMessage","pointer":"/data/message/error/message","type":"string","required":false,"defaultValue":""},` +
		`{"name":"count","pointer":"/items/0/count","type":"integer","required":false,"defaultValue":0},` +
		`{"name":"approved","pointer":"/a~1b/~0key","type":"boolean","required":false,"defaultValue":false},` +
		`{"name":"own","pointer":"/__proto__/token","type":"string","required":false,"defaultValue":""}]}`
	c, issues := Decode(t.Context(), []byte(raw))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	for _, tc := range []struct{ body, product, message string }{
		{`{"data":{"product":{"name":"Sách 📷"}},"items":[{"count":0}],"a/b":{"~key":false}}`, `"Sách 📷"`, `""`},
		{`{"data":{"message":{"error":{"message":"Token expired"}}}}`, `""`, `"Token expired"`},
		{`{"data":null}`, `""`, `""`},
		{`{"data":{"product":null,"message":{"error":null}}}`, `""`, `""`},
		{`{"data":{"product":{"name":null}}}`, `""`, `""`},
		{`null`, `""`, `""`},
		{`{"items":[null]}`, `""`, `""`},
		{`{"items":[]}`, `""`, `""`},
	} {
		values, err := c.ExtractResponse(t.Context(), []byte(tc.body))
		if err != nil || string(values["productName"]) != tc.product || string(values["errorMessage"]) != tc.message || string(values["count"]) != "0" || string(values["approved"]) != "false" {
			t.Fatal(values, err)
		}
	}
	values, err := c.ExtractResponse(t.Context(), []byte(`{"__proto__":{"token":"own property"}}`))
	if err != nil || string(values["own"]) != `"own property"` {
		t.Fatal(values, err)
	}
	for _, body := range []string{
		`{"data":{"product":123}}`, `{"data":{"product":false}}`, `{"data":{"product":"unexpected"}}`,
		`{"data":123}`, `{"data":false}`, `{"data":"unexpected"}`, `123`, `false`, `"unexpected"`,
		`{"items":[123]}`, `{"items":[false]}`, `{"items":["unexpected"]}`,
		`{"data":{"product":{"name":"Valid"},"message":{"error":false}}}`,
		`{"data":{"product":{"name":12}}}`, `{"data":{"product":{"name":{}}}}`,
		`{"data":{"product":{"name":"Valid"},"message":{"error":{"message":[]}}}}`,
		`{"items":[{"count":0.5}]}`, `{"data":null,"data":{}}`, `{"data":"\ud800"}`,
		`{"x":9007199254740992}`, `{} {}`, `not JSON`, strings.Repeat(`[`, 17) + `0` + strings.Repeat(`]`, 17),
	} {
		values, err := c.ExtractResponse(t.Context(), []byte(body))
		var command xerror.CommandError
		if values != nil || !errors.As(err, &command) || command.Code != constants.HTTPResponseExtractionFailed || command.Retryable {
			t.Fatal("invalid response accepted", values, err)
		}
	}
	c.ResponseFields = []ResponseField{{Name: "token", Pointer: "/data/accessToken", Type: "string", Required: true}}
	if values, err := c.ExtractResponse(t.Context(), []byte(`{"data":null}`)); values != nil || err == nil {
		t.Fatal(values, err)
	}
	c.ResponseFields[0].Pointer = "/items/01"
	if _, err := c.ExtractResponse(t.Context(), []byte(`{"items":["token"]}`)); err == nil {
		t.Fatal("noncanonical array index accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.ExtractResponse(ctx, []byte(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestResponseFieldContractAndOutputTypes(t *testing.T) {
	for _, fields := range []string{
		`null`, `[{"name":"statusCode","pointer":"/a","type":"integer","required":true}]`,
		`[{"name":"token","pointer":"data.token","type":"string","required":true}]`,
		`[{"name":"token","pointer":"/bad~2","type":"string","required":true}]`,
		`[{"name":"token","pointer":"/a","type":"string","required":false}]`,
		`[{"name":"token","pointer":"/a","type":"string","required":true,"defaultValue":""}]`,
		`[{"name":"token","pointer":"/a","type":"string","required":null}]`,
		`[{"name":"token","pointer":"/a","type":"string","required":false,"defaultValue":null}]`,
	} {
		if c, _ := Decode(t.Context(), []byte(strings.TrimSuffix(validConfig, "}")+`,"responseFields":`+fields+`}`)); c != nil {
			t.Fatal("invalid field config accepted", fields)
		}
	}
	for _, suffix := range []string{"", `,"responseFields":[]`} {
		c, issues := Decode(t.Context(), []byte(strings.TrimSuffix(validConfig, "}")+suffix+`}`))
		if len(issues) != 0 || len(c.ResponseFields) != 0 {
			t.Fatal(c, issues)
		}
	}
}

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
