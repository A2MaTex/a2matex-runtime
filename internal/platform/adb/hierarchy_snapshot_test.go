package adb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type matchVector struct {
	ID, XML   string
	Display   struct{ Width, Height int }
	Selection elementquery.Selection
	Operands  map[string]json.RawMessage
	Expected  struct {
		Container [4]int
		Target    *struct {
			Bounds                   [4]int
			Point                    [2]int
			Text, ContentDescription string
		}
		Error *struct{ Code, Reason string }
	}
}

func matchVectors(t testing.TB) []matchVector {
	t.Helper()
	data, err := os.ReadFile("testdata/find-element-matcher.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Cases []matchVector }
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}
func vectorRect(points [4]int) image.Rectangle {
	return image.Rect(points[0], points[1], points[2], points[3])
}

func TestHierarchyMatcherPortableVectors(t *testing.T) {
	for _, tc := range matchVectors(t) {
		t.Run(tc.ID, func(t *testing.T) {
			view, err := ParseHierarchySnapshot(t.Context(), []byte(tc.XML))
			if err != nil {
				t.Fatal(err)
			}
			matcher, err := elementquery.NewMatcher(t.Context(), tc.Selection, tc.Operands)
			if err != nil {
				t.Fatal(err)
			}
			got, err := matcher.Match(t.Context(), view, image.Rect(0, 0, tc.Display.Width, tc.Display.Height))
			if tc.Expected.Error != nil {
				var command xerror.CommandError
				var operation *xerror.OperationError
				if !errors.As(err, &command) || !errors.As(err, &operation) || command.Code != tc.Expected.Error.Code || operation.Detail != tc.Expected.Error.Reason || command.Retryable || got != (elementquery.Result{}) {
					t.Fatalf("result=%+v error=%v", got, err)
				}
				return
			}
			if err != nil || got.Container != vectorRect(tc.Expected.Container) {
				t.Fatal(got, err)
			}
			if tc.Expected.Target == nil {
				if got.Target != nil {
					t.Fatal("no-match exposed a target")
				}
				return
			}
			want := tc.Expected.Target
			if got.Target == nil || got.Target.Bounds != vectorRect(want.Bounds) || got.Target.X != want.Point[0] || got.Target.Y != want.Point[1] || got.Target.Text != want.Text || got.Target.ContentDescription != want.ContentDescription {
				t.Fatalf("target=%+v want=%+v", got.Target, want)
			}
		})
	}
}

func TestSnapshotAttributesAndCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, attributes string
		invalid          bool
	}{
		{"unknown attributes", "custom=\"ignored\"", false},
		{"missing attributes", "", false},
		{"known false", "enabled=\"false\" clickable=\"false\" long-clickable=\"false\" checkable=\"false\" checked=\"false\" selected=\"false\" scrollable=\"false\"", false},
		{"unknown boolean", "enabled=\"yes\"", true},
		{"duplicate boolean", "checked=\"true\" checked=\"false\"", true},
		{"duplicate description", "content-desc=\"one\" content-desc=\"two\"", true},
		{"duplicate class", "class=\"A\" class=\"B\"", true},
		{"duplicate package", "package=\"A\" package=\"B\"", true},
		{"overflow bounds", "bounds=\"[0,0][2147483648,10]\"", true},
		{"reversed bounds", "bounds=\"[5,0][1,10]\"", true},
		{"empty bounds", "bounds=\"[0,0][0,10]\"", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`<hierarchy><node resource-id="com.example:id/value" ` + tc.attributes + `/></hierarchy>`)
			// Existing resource-ID queries ignore new boolean metadata and do not need bounds.
			old, err := parseHierarchy(t.Context(), data, "com.example:id/value")
			if err != nil || old.visibleMatches != 1 {
				t.Fatal("aggregate query behavior changed", old, err)
			}
			view, err := ParseHierarchySnapshot(t.Context(), data)
			if tc.invalid {
				if err == nil || view != nil {
					t.Fatal("invalid capture exposed a snapshot", view, err)
				}
				return
			}
			if err != nil || view.Nodes[0].SubtreeEnd != 2 || view.Nodes[1].Parent != 0 || view.Nodes[1].SubtreeEnd != 2 {
				t.Fatal(view, err)
			}
			if tc.name == "known false" {
				n := view.Nodes[1]
				for _, state := range []elementquery.Boolean{n.Enabled, n.Clickable, n.LongClickable, n.Checkable, n.Checked, n.Selected, n.Scrollable} {
					if !state.Known || state.Value {
						t.Fatal(state)
					}
				}
			}
		})
	}
	for _, data := range []string{`<hierarchy><node/></hierarchy><node/>`, `<hierarchy><node text="match"/><node>`, `<!DOCTYPE hierarchy><hierarchy/>`, "<hierarchy>\xff</hierarchy>", strings.Repeat(" ", constants.AndroidHierarchyMaxBytes+1)} {
		view, err := ParseHierarchySnapshot(t.Context(), []byte(data))
		if err == nil || view != nil {
			t.Fatal("partial/invalid document accepted", err)
		}
	}
	view, err := ParseHierarchySnapshot(t.Context(), []byte(`<hierarchy><node text=" Việt &amp; &#x1f600; " content-desc=" mô tả "/></hierarchy>`))
	if err != nil || view.Nodes[1].Text != " Việt & 😀 " || view.Nodes[1].ContentDescription != " mô tả " {
		t.Fatal(view, err)
	}
}

func TestMatcherBooleanAndMissingAttributeSemantics(t *testing.T) {
	base := matchVectors(t)[0]
	for _, attribute := range []string{constants.ElementEnabled, constants.ElementClickable, constants.ElementLongClickable, constants.ElementCheckable, constants.ElementChecked, constants.ElementSelected, constants.ElementScrollable, constants.ElementClassName, constants.ElementPackageName, constants.ElementResourceID, constants.ElementText, constants.ElementContentDescription} {
		t.Run(attribute, func(t *testing.T) {
			selection := base.Selection
			selection.Conditions = []elementquery.Query{{Steps: []elementquery.Step{{Relation: constants.ElementRelationSelf, Predicates: []elementquery.Predicate{{Attribute: attribute, Operator: constants.ElementOperatorEqual, InputKey: "state"}}}}}}
			operands := map[string]json.RawMessage{"listId": base.Operands["listId"], "itemClass": base.Operands["itemClass"]}
			xmlAttribute := map[string]string{constants.ElementLongClickable: "long-clickable", constants.ElementClassName: "class", constants.ElementPackageName: "package", constants.ElementResourceID: "resource-id", constants.ElementContentDescription: "content-desc"}[attribute]
			if xmlAttribute == "" {
				xmlAttribute = attribute
			}
			boolean := attribute != constants.ElementClassName && attribute != constants.ElementPackageName && attribute != constants.ElementResourceID && attribute != constants.ElementText && attribute != constants.ElementContentDescription
			operands["state"] = json.RawMessage(`""`)
			value := ""
			if boolean {
				operands["state"] = json.RawMessage(`false`)
				value = "false"
			}
			// Use resource ID, not class, to identify the item, so class presence can be tested.
			selection.Item.Steps[0].Predicates[0].Attribute = constants.ElementResourceID
			operands["itemClass"] = json.RawMessage(`"example:id/item"`)
			if attribute == constants.ElementResourceID {
				operands["state"] = json.RawMessage(`"example:id/item"`)
			}
			matcher, err := elementquery.NewMatcher(t.Context(), selection, operands)
			if err != nil {
				t.Fatal(err)
			}
			for _, present := range []bool{false, true} {
				extra := ""
				if present && attribute != constants.ElementResourceID {
					extra = fmt.Sprintf(` %s="%s"`, xmlAttribute, value)
				}
				data := `<hierarchy><node resource-id="com.example:id/list" bounds="[0,0][100,200]"><node resource-id="example:id/item" bounds="[0,0][100,90]"` + extra + `/></node></hierarchy>`
				view, err := ParseHierarchySnapshot(t.Context(), []byte(data))
				if err != nil {
					t.Fatal(err)
				}
				got, err := matcher.Match(t.Context(), view, image.Rect(0, 0, 100, 200))
				if err != nil {
					t.Fatal(err)
				}
				want := present || (!boolean && attribute != constants.ElementClassName && attribute != constants.ElementPackageName)
				if (got.Target != nil) != want {
					t.Fatalf("present=%v target=%+v", present, got.Target)
				}
			}
		})
	}
}

// Cancel a real context at a deterministic CPU checkpoint, without timer races.
type checkedContext struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (c *checkedContext) Err() error {
	c.remaining--
	if c.remaining <= 0 {
		c.cancel()
	}
	return c.Context.Err()
}
func cancelledAfter(t *testing.T, checks int) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &checkedContext{Context: ctx, cancel: cancel, remaining: checks}
}

func TestMatcherIsolationCancellationAndGeometry(t *testing.T) {
	tc := matchVectors(t)[0]
	view, err := ParseHierarchySnapshot(t.Context(), []byte(tc.XML))
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := elementquery.NewMatcher(t.Context(), tc.Selection, tc.Operands)
	if err != nil {
		t.Fatal(err)
	}
	tc.Operands["title"][1] = 'X'
	tc.Selection.Conditions[0].Steps[0].Predicates[0].Attribute = "not-an-attribute"
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			width := 100
			if i%2 == 0 {
				width = 50
			}
			got, err := matcher.Match(t.Context(), view, image.Rect(0, 0, width, 200))
			if err != nil || got.Target == nil || got.Target.X != width/2 {
				t.Errorf("isolated result=%+v error=%v", got, err)
			}
		})
	}
	wg.Wait()
	changed, err := ParseHierarchySnapshot(t.Context(), []byte(strings.ReplaceAll(tc.XML, "Phiếu A", "Phiếu B")))
	if err != nil {
		t.Fatal(err)
	}
	got, err := matcher.Match(t.Context(), changed, image.Rect(0, 0, 100, 200))
	if err != nil || got.Target != nil {
		t.Fatal("stale target retained", got, err)
	}
	if snapshot, err := ParseHierarchySnapshot(cancelledAfter(t, 3), []byte(tc.XML)); snapshot != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(snapshot, err)
	}
	if got, err := matcher.Match(cancelledAfter(t, 8), view, image.Rect(0, 0, 100, 200)); got != (elementquery.Result{}) || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	if snapshot, err := ParseHierarchySnapshot(expired, []byte(tc.XML)); snapshot != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(snapshot, err)
	}
	if got, err := matcher.Match(expired, view, image.Rect(0, 0, 100, 200)); got != (elementquery.Result{}) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(got, err)
	}
	for _, display := range []image.Rectangle{image.Rect(0, 0, 0, 1), image.Rect(-1, 0, 100, 200)} {
		if _, err := matcher.Match(t.Context(), view, display); err == nil {
			t.Fatal("invalid display accepted")
		}
	}
	// Shift every real rectangle beyond the representable target edge, but keep a valid display.
	large := &elementquery.Snapshot{Nodes: append([]elementquery.Node(nil), view.Nodes...)}
	for i := 1; i < len(large.Nodes); i++ {
		if large.Nodes[i].HasBounds {
			large.Nodes[i].Bounds = large.Nodes[i].Bounds.Add(image.Pt(100000, 100000))
		}
	}
	if got, err := matcher.Match(t.Context(), large, image.Rect(0, 0, 200000, 200000)); got != (elementquery.Result{}) {
		t.Fatal(got, err)
	} else {
		var command xerror.CommandError
		if !errors.As(err, &command) || command.Code != constants.CommandInputUnsupported {
			t.Fatal(err)
		}
	}
}

func deepMatcherView(t testing.TB, depth int) (*elementquery.Matcher, *elementquery.Snapshot) {
	t.Helper()
	tc := matchVectors(t)[0]
	tc.Selection.Target = elementquery.TargetSelection{Kind: constants.ElementTargetQuery, Query: &elementquery.Query{Steps: []elementquery.Step{
		{Relation: constants.ElementRelationDescendant, Predicates: []elementquery.Predicate{{Attribute: constants.ElementClassName, Operator: constants.ElementOperatorEqual, InputKey: "box"}}},
		{Relation: constants.ElementRelationDescendant, Predicates: []elementquery.Predicate{{Attribute: constants.ElementClassName, Operator: constants.ElementOperatorEqual, InputKey: "button"}}},
	}}}
	tc.Operands["box"] = json.RawMessage(`"Box"`)
	tc.Operands["button"] = json.RawMessage(`"Button"`)
	nested := strings.Repeat(`<node class="Box" bounds="[0,0][100,90]">`, depth) + `<node class="Button" bounds="[10,20][30,40]"/>` + strings.Repeat(`</node>`, depth)
	data := strings.Replace(tc.XML, `</node></node></hierarchy>`, nested+`</node></node></hierarchy>`, 1)
	view, err := ParseHierarchySnapshot(context.Background(), []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := elementquery.NewMatcher(context.Background(), tc.Selection, tc.Operands)
	if err != nil {
		t.Fatal(err)
	}
	return matcher, view
}
func TestMatcherDeepOverlappingPaths(t *testing.T) {
	matcher, view := deepMatcherView(t, 5000)
	got, err := matcher.Match(t.Context(), view, image.Rect(0, 0, 100, 200))
	if err != nil || got.Target == nil || got.Target.X != 20 || got.Target.Y != 30 {
		t.Fatal(got, err)
	}
	t.Logf("matched %d hierarchy nodes without recursion or device IO", len(view.Nodes))
}
func BenchmarkHierarchyMatcher(b *testing.B) {
	for _, depth := range []int{500, 2000} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			matcher, view := deepMatcherView(b, depth)
			b.ReportAllocs()
			for b.Loop() {
				got, err := matcher.Match(b.Context(), view, image.Rect(0, 0, 100, 200))
				if err != nil || got.Target == nil {
					b.Fatal(got, err)
				}
			}
		})
	}
}
