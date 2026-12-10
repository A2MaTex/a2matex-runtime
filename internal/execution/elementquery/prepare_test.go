package elementquery

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestNewMatcherContracts(t *testing.T) {
	for _, tc := range []struct {
		name, operation, container, keyword string
		invalid                             bool
	}{
		{"qualified", "EQ", `"example:id/list"`, `"Việt"`, false},
		{"unqualified", "CONTAINS", `"homeLazyColumn"`, `"Việt 😀"`, false},
		{"empty keyword", "EQ", `"list"`, `""`, true},
		{"empty container", "EQ", `""`, `"Việt"`, true},
		{"wrong type", "EQ", `"list"`, `12`, true},
		{"unpaired surrogate", "EQ", `"list"`, `"\ud800"`, true},
		{"unpaired ID", "EQ", `"\ud800"`, `"Việt"`, true},
		{"unsupported operation", "STARTS_WITH", `"list"`, `"Việt"`, true},
		{"NUL is not message policy", "CONTAINS", `"list"`, `"\u0000"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := map[string]json.RawMessage{"containerResourceId": json.RawMessage(tc.container), "keyword": json.RawMessage(tc.keyword)}
			matcher, err := NewMatcher(t.Context(), tc.operation, inputs)
			if !tc.invalid {
				if err != nil || matcher == nil {
					t.Fatal(matcher, err)
				}
				return
			}
			var command xerror.CommandError
			if matcher != nil || !errors.As(err, &command) || command.Code != constants.CommandInputUnsupported {
				t.Fatal(matcher, err)
			}
		})
	}
	long, _ := json.Marshal(strings.Repeat("Việt 😀", 5000))
	inputs := map[string]json.RawMessage{"containerResourceId": json.RawMessage(`"list"`), "keyword": long}
	if _, err := NewMatcher(t.Context(), "EQ", inputs); err != nil {
		t.Fatal(err)
	}
	delete(inputs, "keyword")
	if _, err := NewMatcher(t.Context(), "EQ", inputs); err == nil {
		t.Fatal("missing input accepted")
	}
	inputs["keyword"] = long
	inputs["extra"] = long
	if _, err := NewMatcher(t.Context(), "EQ", inputs); err == nil {
		t.Fatal("extra input accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if matcher, err := NewMatcher(ctx, "EQ", nil); matcher != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(matcher, err)
	}
	if _, err := (&Matcher{}).Match(t.Context(), nil, image.Rect(0, 0, 100, 200)); err == nil {
		t.Fatal("zero matcher accepted")
	}
}
