package report

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func reportJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBackendNamesAndValues(t *testing.T) {
	data, err := os.ReadFile("../../validation/testdata/save-report-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		NameCases []struct {
			Name, ValueJSON string
			Repeat          int
			Valid           bool
		}
		SizeCases []struct {
			Name, FieldName, Character string
			Count                      int
			Valid                      bool
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.NameCases) != 10 || len(fixture.SizeCases) != 4 {
		t.Fatal("incomplete fixture")
	}
	for _, tc := range fixture.NameCases {
		t.Run(tc.Name, func(t *testing.T) {
			name := json.RawMessage(tc.ValueJSON)
			if tc.Repeat > 0 {
				var value string
				if err := json.Unmarshal(name, &value); err != nil {
					t.Fatal(err)
				}
				name = reportJSON(t, strings.Repeat(value, tc.Repeat))
			}
			raw := ir.Object{"fields": json.RawMessage(`[{"name":` + string(name) + `,"type":"string","inputKey":"value1"}]`)}
			c, issues, err := DecodeConfig(t.Context(), raw)
			if err != nil || (c != nil && len(issues) == 0) != tc.Valid {
				t.Fatal(c, issues, err)
			}
		})
	}
	for _, tc := range fixture.SizeCases {
		t.Run(tc.Name, func(t *testing.T) {
			c := &Config{Fields: []Field{{Name: tc.FieldName, Type: "string", InputKey: "v"}}}
			value := reportJSON(t, strings.Repeat(tc.Character, tc.Count))
			encoded, err := EncodeValues(t.Context(), c.Columns(), ir.Object{tc.FieldName: value})
			if (err == nil) != tc.Valid {
				t.Fatalf("bytes=%d err=%v", len(encoded), err)
			}
			bindings := ir.Object{"v": reportJSON(t, map[string]any{"kind": "LITERAL", "value": strings.Repeat(tc.Character, tc.Count)})}
			valid, err := c.LiteralBudgetValid(t.Context(), bindings, "kind")
			if err != nil || valid != tc.Valid {
				t.Fatal(valid, err)
			}
		})
	}
	for _, tc := range []struct {
		name, kind, raw string
		valid           bool
	}{
		{"empty", "string", `""`, true}, {"Unicode", "string", `"Tiếng Việt 📷"`, true},
		{"control value", "string", `"\n"`, true}, {"surrogate", "string", `"\ud800"`, false},
		{"invalid UTF8", "string", string([]byte{'"', 0xff, '"'}), false},
		{"zero", "number", `0`, true}, {"negative zero", "number", `-0`, true},
		{"fraction", "number", `1.25`, true}, {"unsafe integer", "number", `9007199254740992`, false},
		{"overflow", "number", `1e999`, false}, {"false", "boolean", `false`, true},
		{"null", "string", `null`, false}, {"array", "string", `[]`, false},
		{"object", "string", `{}`, false}, {"wrong type", "number", `"1"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ValidValue(json.RawMessage(tc.raw), tc.kind) != tc.valid {
				t.Fatal(tc.raw)
			}
		})
	}
}

func TestConfigSchemaOwnershipAndCancellation(t *testing.T) {
	config := ir.Object{"fields": reportJSON(t, []Field{{Name: "__proto__", Type: "number", InputKey: "value1"}})}
	c, issues, err := DecodeConfig(t.Context(), config)
	if err != nil || len(issues) != 0 {
		t.Fatal(issues, err)
	}
	inputs, columns := c.Inputs(), c.Columns()
	inputs["value1"] = "string"
	columns[0].Name = "changed"
	if c.Inputs()["value1"] != "number" || c.Columns()[0].Name != "__proto__" {
		t.Fatal("shared config mutated")
	}
	for _, raw := range []string{`{}`, `{"fields":null}`, `{"fields":[]}`, `{"fields":[null]}`, `{"fields":[{"name":"A","type":"integer","inputKey":"v"}]}`, `{"fields":[{"name":"A","type":"string","inputKey":"v","default":""}]}`, `{"fields":[],"other":1}`} {
		var object ir.Object
		if err := json.Unmarshal([]byte(raw), &object); err != nil {
			t.Fatal(err)
		}
		if got, issues, err := DecodeConfig(t.Context(), object); err != nil || got != nil || len(issues) == 0 {
			t.Fatal(raw, got, issues, err)
		}
	}
	tooMany := make([]Field, constants.ReportMaxFields+1)
	if c, issues, err := DecodeConfig(t.Context(), ir.Object{"fields": reportJSON(t, tooMany)}); err != nil || c != nil || len(issues) == 0 {
		t.Fatal("field bound")
	}
	doc := &ir.Document{Nodes: []ir.Node{{Type: constants.SaveReportNodeType, Config: config}, {Type: constants.SaveReportNodeType, Config: config}}}
	got, err := DocumentColumns(t.Context(), doc)
	if err != nil || !slices.Equal(got, c.Columns()) {
		t.Fatal(got, err)
	}
	doc.Nodes[1].Config = ir.Object{"fields": reportJSON(t, []Field{{Name: "Other", Type: "number", InputKey: "v"}})}
	if _, err := DocumentColumns(t.Context(), doc); !errors.Is(err, xerror.ErrReportInvalid) {
		t.Fatal(err)
	}
	if got, err := DocumentColumns(t.Context(), &ir.Document{}); got != nil || err != nil {
		t.Fatal(got, err)
	}
	encoded, err := EncodeValues(t.Context(), c.Columns(), ir.Object{"__proto__": json.RawMessage(`-0`)})
	if err != nil || string(encoded) != `{"__proto__":-0}` {
		t.Fatal(string(encoded), err)
	}
	for _, values := range []ir.Object{nil, {"wrong": json.RawMessage(`0`)}, {"__proto__": json.RawMessage(`null`)}, {"__proto__": json.RawMessage(`0`), "extra": json.RawMessage(`1`)}} {
		if _, err := EncodeValues(t.Context(), c.Columns(), values); !errors.Is(err, xerror.ErrReportInvalid) {
			t.Fatal(values, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := DecodeConfig(ctx, config); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := DocumentColumns(ctx, &ir.Document{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := EncodeValues(ctx, c.Columns(), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := c.LiteralBudgetValid(ctx, nil, "kind"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDecodeStoredColumns(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{}`, ``, `[{"name":"A","type":"string","extra":true}]`, `[{"name":"A"}]`, `[{"name":"A","type":"integer"}]`, `[{"name":"\ud800","type":"string"}]`, `[{"name":"A","type":"string"},{"name":"A","type":"number"}]`} {
		if _, err := DecodeColumns(t.Context(), json.RawMessage(raw)); !errors.Is(err, xerror.ErrReportInvalid) {
			t.Fatal(raw, err)
		}
	}
	got, err := DecodeColumns(t.Context(), json.RawMessage(`[{"name":"Cửa hàng 📷","type":"string"},{"name":"Count","type":"number"}]`))
	if err != nil || len(got) != 2 || got[0].Name != "Cửa hàng 📷" {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := DecodeColumns(ctx, json.RawMessage(`[]`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
