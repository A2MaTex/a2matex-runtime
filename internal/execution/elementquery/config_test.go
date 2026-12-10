package elementquery

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestFindConfigStrictShapeAndSharedLimits(t *testing.T) {
	data, err := os.ReadFile("../../validation/testdata/find-element-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RuntimeIR map[string]struct{ Nodes []struct{ Config ir.Object } }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, field, value string
		valid              bool
	}{
		{"large counts", "search", `{"direction":"DOWN","maxScrolls":9007199254740991,"searchTimeoutMs":9007199254740991,"distancePercent":100,"durationMs":60000,"settleMs":9007199254740991}`, true},
		{"integer valued number", "search", `{"direction":"DOWN","maxScrolls":1.0,"searchTimeoutMs":1e3,"distancePercent":100,"durationMs":300,"settleMs":0}`, true},
		{"null search", "search", `null`, false},
		{"unknown nested key", "container", `{"steps":[{"relation":"DESCENDANT","predicates":[{"attribute":"text","operator":"EQ","inputKey":"a","unexpected":true}]}]}`, false},
		{"null conditions", "conditions", `null`, false},
		{"null target query", "target", `{"kind":"SELF","query":null}`, false},
		{"empty query target", "target", `{"kind":"QUERY","query":{"steps":[]}}`, false},
		{"fractional count", "search", `{"direction":"DOWN","maxScrolls":1.5,"searchTimeoutMs":1000,"distancePercent":65,"durationMs":300,"settleMs":0}`, false},
		{"string count", "search", `{"direction":"DOWN","maxScrolls":"1","searchTimeoutMs":1000,"distancePercent":65,"durationMs":300,"settleMs":0}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := make(ir.Object)
			for k, v := range fixture.RuntimeIR["base"].Nodes[1].Config {
				raw[k] = v
			}
			raw[tc.field] = json.RawMessage(tc.value)
			c, issues, err := DecodeConfig(t.Context(), raw)
			if err != nil || (len(issues) == 0) != tc.valid {
				t.Fatal(c, issues, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := DecodeConfig(ctx, nil); err != context.Canceled {
		t.Fatal(err)
	}
	// Key spelling is independent of ordinary workflow-input names.
	raw := fixture.RuntimeIR["base"].Nodes[1].Config
	var container Query
	json.Unmarshal(raw["container"], &container)
	container.Steps[0].Predicates[0].InputKey = "list_id"
	raw["container"], _ = json.Marshal(container)
	parsed, issues, err := DecodeConfig(t.Context(), raw)
	if err != nil || len(issues) > 0 || parsed.Operands["list_id"].Attribute != constants.ElementResourceID {
		t.Fatal(parsed, issues, err)
	}
}
