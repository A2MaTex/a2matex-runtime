// Package callapi defines pure Call API contracts. It performs no network or artifact IO.
package callapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type Row struct {
	Name     string `json:"name"`
	InputKey string `json:"inputKey"`
	Type     string `json:"type,omitempty"`
}
type Slot struct {
	Pointer  string `json:"pointer"`
	InputKey string `json:"inputKey"`
}
type Authorization struct {
	Type      string `json:"type"`
	Name      string `json:"name,omitempty"`
	Placement string `json:"placement,omitempty"`
	InputKey  string `json:"inputKey,omitempty"`
}
type Body struct {
	Type              string          `json:"type"`
	Template          json.RawMessage `json:"template,omitempty"`
	Slots             []Slot          `json:"slots,omitempty"`
	Fields            []Row           `json:"fields,omitempty"`
	ArtifactRetention string          `json:"artifactRetention,omitempty"`
}
type Config struct {
	template      any           // Immutable JSON tree owned by this decoded config.
	Method        string        `json:"method"`
	Origin        string        `json:"origin"`
	Query         []Row         `json:"query"`
	Headers       []Row         `json:"headers"`
	Authorization Authorization `json:"authorization"`
	Body          Body          `json:"body"`
	ResponseMode  string        `json:"responseMode"`
}
type Input struct {
	Location string
	Path     []any
}

var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
var numericHostLabel = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
var arrayIndex = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
var reservedHeaders = []string{"authorization", "proxy-authorization", "cookie", "host", "content-type", "content-length", "transfer-encoding", "connection", "trailer", "te", "upgrade", "expect", "accept-encoding", "proxy-connection", "keep-alive"}

// ValidOrigin checks canonical syntax only. T35 owns resolution and dial policy.
func ValidOrigin(value string) bool {
	if !utf8.ValidString(value) || strings.ContainsAny(value, "\\\t\r\n ") {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || value != "https://"+u.Host {
		return false
	}
	host := u.Hostname()
	if host == "" || host != strings.ToLower(host) {
		return false
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 || n == 443 || strconv.Itoa(n) != p {
			return false
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if addr, e := netip.ParseAddr(host); e == nil {
		if addr.Is4In6() {
			b := addr.As16()
			canonical := "::ffff:" + strconv.FormatUint(uint64(b[12])<<8|uint64(b[13]), 16) + ":" + strconv.FormatUint(uint64(b[14])<<8|uint64(b[15]), 16)
			return host == canonical
		}
		return addr.String() == host
	}
	if strings.ContainsAny(host, ":%[]") || strings.ContainsFunc(host, func(r rune) bool { return r > 127 || r <= 32 || strings.ContainsRune("#/:<>?@[\\]^|", r) }) {
		return false
	}
	// WHATWG URL interprets numeric final labels as IPv4. Noncanonical spellings reject.
	last := strings.TrimSuffix(host, ".")
	last = last[strings.LastIndex(last, ".")+1:]
	return !numericHostLabel.MatchString(last)
}

// decodeJSON bounds work and rejects surrogate replacement before building the JSON tree.
func decodeJSON(ctx context.Context, raw []byte) (any, bool) {
	if len(raw) > constants.RuntimeIRMaxContentBytes || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, false
	}
	for i := 0; i < len(raw); i++ {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil, false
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
			return nil, false
		}
		if _, ok := ir.DecodeScalarString(raw[start : i+1]); !ok {
			return nil, false
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	depth := 0
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		t, e := d.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, false
		}
		switch v := t.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
				if depth > constants.CallAPIMaxJSONDepth+constants.CallAPIConfigDepthAllowance {
					return nil, false
				}
			} else {
				depth--
			}
		case json.Number:
			f, e := v.Float64()
			if e != nil || math.IsInf(f, 0) || math.Abs(f) > constants.MaxSafeInteger {
				return nil, false
			}
		}
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	encoded, err := json.Marshal(value)
	return value, err == nil && len(encoded) <= constants.CallAPIMaxConfigBytes
}

func exact(raw json.RawMessage, names ...string) bool {
	var obj ir.Object
	if json.Unmarshal(raw, &obj) != nil || obj == nil || len(obj) != len(names) {
		return false
	}
	for _, name := range names {
		if _, ok := obj[name]; !ok {
			return false
		}
	}
	return true
}
func validName(s string) bool {
	return s != "" && len(utf16.Encode([]rune(s))) <= constants.WorkflowIdentifierMaxUTF16 && !strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 })
}
func validHeader(s string) bool {
	lower := strings.ToLower(s)
	return validName(s) && headerName.MatchString(s) && !slices.Contains(reservedHeaders, lower) && !strings.HasPrefix(lower, "proxy-")
}

// Decode returns field-relative issues; no request values are included in errors.
func Decode(ctx context.Context, raw json.RawMessage) (*Config, [][]any) {
	bad := func(path ...any) (*Config, [][]any) { return nil, [][]any{path} }
	value, withinEnvelope := decodeJSON(ctx, raw)
	if !withinEnvelope || !exact(raw, "method", "origin", "query", "headers", "authorization", "body", "responseMode") {
		return bad()
	}
	var c Config
	if json.Unmarshal(raw, &c) != nil {
		return bad()
	}
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}, c.Method) {
		return bad("method")
	}
	if !ValidOrigin(c.Origin) {
		return bad("origin")
	}
	if !slices.Contains([]string{"REQUIRE_2XX", "RETURN_STATUS"}, c.ResponseMode) {
		return bad("responseMode")
	}
	var obj ir.Object
	_ = json.Unmarshal(raw, &obj)
	a := c.Authorization
	switch a.Type {
	case "NONE":
		if !exact(obj["authorization"], "type") {
			return bad("authorization")
		}
	case "BEARER":
		if !exact(obj["authorization"], "type", "inputKey") {
			return bad("authorization")
		}
	case "API_KEY":
		if !exact(obj["authorization"], "type", "name", "placement", "inputKey") || !validName(a.Name) || !slices.Contains([]string{"HEADER", "QUERY"}, a.Placement) {
			return bad("authorization")
		}
	default:
		return bad("authorization")
	}
	switch c.Body.Type {
	case "NONE":
		if !exact(obj["body"], "type") {
			return bad("body")
		}
	case "JSON":
		if !exact(obj["body"], "type", "template", "slots") || c.Body.Slots == nil {
			return bad("body")
		}
	case "FORM":
		if !exact(obj["body"], "type", "fields") || c.Body.Fields == nil {
			return bad("body")
		}
	case "MULTIPART":
		if !exact(obj["body"], "type", "fields", "artifactRetention") || c.Body.Fields == nil || !slices.Contains([]string{"KEEP", "RELEASE_AFTER_CONFIRM"}, c.Body.ArtifactRetention) {
			return bad("body")
		}
	default:
		return bad("body")
	}
	if (c.Method == "GET" || c.Method == "HEAD") && c.Body.Type != "NONE" {
		return bad("body")
	}
	// Validate row shapes separately so inactive union fields cannot be smuggled in.
	for _, group := range []string{"query", "headers"} {
		var rows []json.RawMessage
		if json.Unmarshal(obj[group], &rows) != nil || rows == nil {
			return bad(group)
		}
		for i, row := range rows {
			if !exact(row, "name", "inputKey") {
				return bad(group, i)
			}
		}
	}
	var bodyObj ir.Object
	_ = json.Unmarshal(obj["body"], &bodyObj)
	if c.Body.Type == "FORM" || c.Body.Type == "MULTIPART" {
		var rows []json.RawMessage
		_ = json.Unmarshal(bodyObj["fields"], &rows)
		for i, row := range rows {
			names := []string{"name", "inputKey"}
			if c.Body.Type == "MULTIPART" {
				names = append(names, "type")
			}
			if !exact(row, names...) {
				return bad("body", "fields", i)
			}
		}
	}
	if c.Body.Type == "JSON" {
		c.template = value.(map[string]any)["body"].(map[string]any)["template"]
		var rows []json.RawMessage
		_ = json.Unmarshal(bodyObj["slots"], &rows)
		seen := map[string]bool{}
		for i, row := range rows {
			p := c.Body.Slots[i].Pointer
			keys, validPointer := pointerKeys(p)
			_, found := resolve(c.template, keys)
			if !exact(row, "pointer", "inputKey") || seen[p] || !validPointer || !found {
				return bad("body", "slots", i, "pointer")
			}
			seen[p] = true
		}
	}
	headers := map[string]bool{}
	for i, r := range c.Query {
		if !validName(r.Name) {
			return bad("query", i, "name")
		}
	}
	for i, r := range c.Headers {
		lower := strings.ToLower(r.Name)
		if !validHeader(r.Name) || headers[lower] {
			return bad("headers", i, "name")
		}
		headers[lower] = true
	}
	for i, r := range c.Body.Fields {
		if !validName(r.Name) {
			return bad("body", "fields", i, "name")
		}
		if c.Body.Type == "MULTIPART" && !slices.Contains([]string{"TEXT", "ARTIFACT"}, r.Type) {
			return bad("body", "fields", i, "type")
		}
	}
	if a.Type == "API_KEY" {
		if a.Placement == "HEADER" {
			if !validHeader(a.Name) || headers[strings.ToLower(a.Name)] {
				return bad("authorization", "name")
			}
		} else {
			for _, r := range c.Query {
				if r.Name == a.Name {
					return bad("authorization", "name")
				}
			}
		}
	}
	inputs := c.Inputs()
	count := 1 + len(c.Query)
	count += len(c.Headers) + len(c.Body.Slots) + len(c.Body.Fields)
	if a.Type != "NONE" {
		count++
	}
	if count > constants.RuntimeIRMaxFields || len(c.Query)+len(c.Headers)+len(c.Body.Slots)+len(c.Body.Fields) > constants.RuntimeIRMaxFields {
		return bad()
	}
	// Inputs maps overwrite duplicates, so compare the declaration count as well.
	if count != len(inputs) {
		seen := map[string]bool{"requestPath": true}
		for _, entry := range c.declarations()[1:] {
			if seen[entry.key] {
				return bad(entry.input.Path...)
			}
			seen[entry.key] = true
		}
	}
	for key, in := range inputs {
		if !ir.ValidFieldName(key) {
			return bad(in.Path...)
		}
	}
	return &c, nil
}

type declaration struct {
	key   string
	input Input
}

func (c *Config) declarations() []declaration {
	entries := []declaration{{"requestPath", Input{Location: "path"}}}
	for _, group := range []struct {
		name, location string
		rows           []Row
	}{{"query", "query", c.Query}, {"headers", "header", c.Headers}} {
		for i, r := range group.rows {
			entries = append(entries, declaration{r.InputKey, Input{group.location, []any{group.name, i, "inputKey"}}})
		}
	}
	a := c.Authorization
	if a.Type != "NONE" {
		loc := "bearer"
		if a.Type == "API_KEY" {
			loc = "apiKeyQuery"
			if a.Placement == "HEADER" {
				loc = "apiKeyHeader"
			}
		}
		entries = append(entries, declaration{a.InputKey, Input{loc, []any{"authorization", "inputKey"}}})
	}
	for i, s := range c.Body.Slots {
		entries = append(entries, declaration{s.InputKey, Input{"json", []any{"body", "slots", i, "inputKey"}}})
	}
	for i, r := range c.Body.Fields {
		loc := "form"
		if c.Body.Type == "MULTIPART" {
			loc = "text"
			if r.Type == "ARTIFACT" {
				loc = "artifact"
			}
		}
		entries = append(entries, declaration{r.InputKey, Input{loc, []any{"body", "fields", i, "inputKey"}}})
	}
	return entries
}
func (c *Config) Inputs() map[string]Input {
	m := make(map[string]Input)
	for _, e := range c.declarations() {
		m[e.key] = e.input
	}
	return m
}
func AcceptsType(location, kind string) bool {
	if slices.Contains([]string{"path", "bearer", "apiKeyQuery", "apiKeyHeader", "artifact"}, location) {
		return kind == "string"
	}
	return slices.Contains([]string{"string", "integer", "number", "boolean"}, kind)
}
func ValidValue(raw json.RawMessage, location string) bool {
	var value any
	if !utf8.Valid(raw) || json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case string:
		if _, ok := ir.DecodeScalarString(raw); !ok {
			return false
		}
		switch location {
		case "path":
			return strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//") && !strings.ContainsAny(v, "\\?#") && !strings.ContainsFunc(v, func(r rune) bool { return r < 32 || r == 127 })
		case "bearer":
			return v != "" && !strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF || r < 32 || r == 127 })
		case "apiKeyQuery", "artifact":
			return v != ""
		case "apiKeyHeader":
			if v == "" {
				return false
			}
			fallthrough
		case "header":
			return !strings.ContainsFunc(v, func(r rune) bool { return (r < 32 && r != '\t') || r == 127 })
		}
		return true
	case float64:
		return AcceptsType(location, "number") && !math.IsInf(v, 0) && math.Abs(v) <= constants.MaxSafeInteger
	case bool:
		return AcceptsType(location, "boolean")
	default:
		return false
	}
}
func pointerKeys(pointer string) ([]string, bool) {
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	keys := strings.Split(pointer[1:], "/")
	for i, key := range keys {
		for j := 0; j < len(key); j++ {
			if key[j] == '~' {
				if j+1 >= len(key) || (key[j+1] != '0' && key[j+1] != '1') {
					return nil, false
				}
				j++
			}
		}
		keys[i] = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
	}
	return keys, true
}
func resolve(value any, keys []string) (any, bool) {
	for _, key := range keys {
		switch obj := value.(type) {
		case map[string]any:
			var ok bool
			value, ok = obj[key]
			if !ok {
				return nil, false
			}
		case []any:
			if !arrayIndex.MatchString(key) {
				return nil, false
			}
			n, e := strconv.Atoi(key)
			if e != nil || n >= len(obj) {
				return nil, false
			}
			value = obj[n]
		default:
			return nil, false
		}
	}
	switch value.(type) {
	case map[string]any, []any:
		return nil, false
	}
	return value, true
}

// cloneTemplate protects the immutable decoded tree while substituting literal slots.
func cloneTemplate(value any) any {
	switch v := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(v))
		for key, child := range v {
			copy[key] = cloneTemplate(child)
		}
		return copy
	case []any:
		copy := make([]any, len(v))
		for i, child := range v {
			copy[i] = cloneTemplate(child)
		}
		return copy
	default:
		return value
	}
}

// LiteralBudgetsValid counts only known literals. T38 checks complete resolved requests.
func (c *Config) LiteralBudgetsValid(bindings ir.Object, tag string) bool {
	values := map[string]any{}
	inputs := c.Inputs()
	for key, raw := range bindings {
		var b ir.Object
		_ = json.Unmarshal(raw, &b)
		var kind string
		_ = json.Unmarshal(b[tag], &kind)
		if kind == constants.InputSourceLiteral {
			var v any
			if json.Unmarshal(b["value"], &v) == nil {
				values[key] = v
				if in, ok := inputs[key]; ok && !ValidValue(b["value"], in.Location) {
					return true
				}
			}
		}
	}
	text := func(key string) string {
		v, ok := values[key]
		if !ok {
			return ""
		}
		if s, ok := v.(string); ok {
			return s
		}
		// Scalars decoded from valid JSON cannot fail marshaling. Normalize numeric
		// zero for text fields, matching String(0) on the Backend.
		if n, ok := v.(float64); ok && n == 0 {
			return "0"
		}
		encoded, _ := json.Marshal(v)
		return string(encoded)
	}
	query := func(rows []Row) string {
		parts := make([]string, 0, len(rows))
		for _, r := range rows {
			parts = append(parts, url.QueryEscape(r.Name)+"="+url.QueryEscape(text(r.InputKey)))
		}
		return strings.Join(parts, "&")
	}
	rows := slices.Clone(c.Query)
	a := c.Authorization
	if a.Type == "API_KEY" && a.Placement == "QUERY" {
		rows = append(rows, Row{Name: a.Name, InputKey: a.InputKey})
	}
	path := "/"
	if p, ok := values["requestPath"].(string); ok {
		segments := strings.Split(p, "/")
		for i, s := range segments {
			segments[i] = url.PathEscape(s)
		}
		path = strings.Join(segments, "/")
	}
	q := query(rows)
	if q != "" {
		path += "?" + q
	}
	if len(c.Origin)+len(path) > constants.CallAPIMaxURLBytes {
		return false
	}
	headers := 2
	for _, r := range c.Headers {
		headers += len(r.Name) + len(text(r.InputKey)) + 4
	}
	if a.Type == "BEARER" {
		headers += len("Authorization: Bearer \r\n") + len(text(a.InputKey))
	}
	if a.Type == "API_KEY" && a.Placement == "HEADER" {
		headers += len(a.Name) + len(text(a.InputKey)) + 4
	}
	if headers > constants.CallAPIMaxHeaderBytes {
		return false
	}
	switch c.Body.Type {
	case "FORM":
		return len(query(c.Body.Fields)) <= constants.CallAPIMaxTextBodyBytes
	case "MULTIPART":
		n := 0
		for _, r := range c.Body.Fields {
			n += len(r.Name)
			if r.Type == "TEXT" {
				n += len(text(r.InputKey))
			}
		}
		return n <= constants.CallAPIMaxTextBodyBytes
	case "JSON":
		v := cloneTemplate(c.template)
		for _, slot := range c.Body.Slots {
			keys, _ := pointerKeys(slot.Pointer)
			obj := v
			for _, key := range keys[:len(keys)-1] {
				switch o := obj.(type) {
				case map[string]any:
					obj = o[key]
				case []any:
					n, _ := strconv.Atoi(key)
					obj = o[n]
				}
			}
			replacement, ok := values[slot.InputKey]
			if !ok {
				replacement = float64(0)
			}
			last := keys[len(keys)-1]
			switch o := obj.(type) {
			case map[string]any:
				o[last] = replacement
			case []any:
				n, _ := strconv.Atoi(last)
				o[n] = replacement
			}
		}
		encoded, err := json.Marshal(v)
		return err == nil && len(encoded) <= constants.CallAPIMaxTextBodyBytes
	}
	return true
}
