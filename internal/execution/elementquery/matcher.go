package elementquery

import (
	"context"
	"image"
	"slices"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type workspace struct {
	nodes         []Node
	clips         []image.Rectangle
	parents       []bool
	current, next []int
}

// Match selects one target in one completed capture. A nil target is a completed no-match.
func (m *Matcher) Match(ctx context.Context, view *Snapshot, display image.Rectangle) (result Result, err error) {
	defer func() {
		if cause := ctx.Err(); cause != nil {
			result = Result{}
			err = xerror.WithOperation("match_element", cause)
		}
	}()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if m == nil || len(m.container) == 0 || len(m.item) == 0 || len(m.conditions) == 0 ||
		(m.policy != constants.ElementMatchFirst && m.policy != constants.ElementMatchRequireUnique) {
		return Result{}, invalidSelection()
	}
	if display.Min != (image.Point{}) || display.Empty() {
		return Result{}, queryError("match_element", "display_invalid", constants.CommandInputUnsupported, "Android element selection requires valid display bounds")
	}
	w, err := newWorkspace(ctx, view, display)
	if err != nil {
		return Result{}, err
	}
	containers, err := w.query(ctx, 0, m.container, 2)
	if err != nil {
		return Result{}, err
	}
	if len(containers) == 0 {
		return Result{}, queryError("match_element", "container_missing", constants.ElementContainerNotFound, "Android list container was not found")
	}
	if len(containers) > 1 {
		return Result{}, ambiguous("container_ambiguous")
	}
	container := containers[0]
	candidates, err := w.query(ctx, container, m.item, 0)
	if err != nil {
		return Result{}, err
	}
	// Further queries reuse the frontiers; retain only the disjoint item indices.
	items := slices.Clone(candidates)
	end := 0
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if item < end {
			return Result{}, ambiguous("nested_items")
		}
		end = w.nodes[item].SubtreeEnd
	}
	selected := -1
	for _, item := range items {
		matches := true
		for _, condition := range m.conditions {
			found, err := w.query(ctx, item, condition, 1)
			if err != nil {
				return Result{}, err
			}
			if len(found) == 0 {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		if selected >= 0 {
			return Result{}, ambiguous("items_ambiguous")
		}
		selected = item
		if m.policy == constants.ElementMatchFirst {
			break
		}
	}
	result.Container = w.clips[container]
	if selected < 0 {
		return result, nil
	}
	if len(m.target) > 0 {
		targets, err := w.query(ctx, selected, m.target, 2)
		if err != nil {
			return Result{}, err
		}
		if len(targets) == 0 {
			return Result{}, queryError("match_element", "target_missing", constants.ElementTargetNotFound, "Android target was not found in the selected item")
		}
		if len(targets) > 1 {
			return Result{}, ambiguous("target_ambiguous")
		}
		selected = targets[0]
	}
	bounds := w.clips[selected]
	if bounds.Min.X < 0 || bounds.Min.Y < 0 || bounds.Max.X > constants.MaxAndroidPixelCoordinate || bounds.Max.Y > constants.MaxAndroidPixelCoordinate {
		return Result{}, queryError("match_element", "target_geometry_invalid", constants.CommandInputUnsupported, "Android target bounds cannot be represented by this Runtime")
	}
	target := w.nodes[selected]
	result.Target = &Target{Bounds: bounds, X: bounds.Min.X + bounds.Dx()/2, Y: bounds.Min.Y + bounds.Dy()/2, Text: target.Text, ContentDescription: target.ContentDescription}
	return result, nil
}

func ambiguous(reason string) error {
	return queryError("match_element", reason, constants.ElementAmbiguous, "Android element selection is ambiguous")
}

func newWorkspace(ctx context.Context, view *Snapshot, display image.Rectangle) (*workspace, error) {
	invalid := func() error {
		return queryError("match_element", "snapshot_invalid", constants.CommandFailed, "Android UI hierarchy is invalid")
	}
	if view == nil || len(view.Nodes) == 0 || view.Nodes[0].Parent != -1 || view.Nodes[0].SubtreeEnd != len(view.Nodes) {
		return nil, invalid()
	}
	w := &workspace{nodes: view.Nodes, clips: make([]image.Rectangle, len(view.Nodes)), parents: make([]bool, len(view.Nodes))}
	w.clips[0] = display
	for index := 1; index < len(view.Nodes); index++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		node := view.Nodes[index]
		if node.Parent < 0 || node.Parent >= index || node.SubtreeEnd <= index || node.SubtreeEnd > view.Nodes[node.Parent].SubtreeEnd || view.Nodes[node.Parent].SubtreeEnd <= index {
			return nil, invalid()
		}
		clip := w.clips[node.Parent]
		if !node.Visible {
			continue
		}
		if node.HasBounds {
			if node.Bounds.Min.X > node.Bounds.Max.X || node.Bounds.Min.Y > node.Bounds.Max.Y {
				return nil, invalid()
			}
			clip = clip.Intersect(node.Bounds)
		}
		w.clips[index] = clip
	}
	return w, nil
}

// query scans the union of anchor subtrees once per step, preserving XML order.
// limit applies only to final endpoints; zero requests all endpoints.
func (w *workspace) query(ctx context.Context, anchor int, query preparedQuery, limit int) ([]int, error) {
	current, next := w.current[:0], w.next[:0]
	current = append(current, anchor)
	for stepIndex, step := range query {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next = next[:0]
		last := stepIndex == len(query)-1
		if step.relation == constants.ElementRelationChild {
			for _, index := range current {
				w.parents[index] = true
			}
		}
		scannedEnd := 0
	anchors:
		for _, index := range current {
			start, end := index+1, w.nodes[index].SubtreeEnd
			if step.relation == constants.ElementRelationSelf {
				start, end = index, index+1
			}
			start = max(start, scannedEnd)
			for candidate := start; candidate < end; candidate++ {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if step.relation == constants.ElementRelationChild && !w.parents[w.nodes[candidate].Parent] {
					continue
				}
				if w.clips[candidate].Empty() || (last && (!w.nodes[candidate].HasBounds || candidate == 0)) {
					continue
				}
				if !matchesNode(w.nodes[candidate], step.predicates) {
					continue
				}
				next = append(next, candidate)
				if last && limit > 0 && len(next) >= limit {
					break anchors
				}
			}
			scannedEnd = max(scannedEnd, end)
		}
		if step.relation == constants.ElementRelationChild {
			for _, index := range current {
				w.parents[index] = false
			}
		}
		current, next = next, current
		if len(current) == 0 {
			break
		}
	}
	w.current, w.next = current, next
	return current, nil
}

func matchesNode(node Node, predicates []preparedPredicate) bool {
	for _, p := range predicates {
		if p.isBoolean {
			state := node.boolean(p.attribute)
			if !state.Known || state.Value != p.boolean {
				return false
			}
			continue
		}
		value, known := node.text(p.attribute)
		if !known {
			return false
		}
		switch p.operator {
		case constants.ElementOperatorEqual:
			if value != p.text {
				return false
			}
		case constants.ElementOperatorContains:
			if !strings.Contains(value, p.text) {
				return false
			}
		case constants.ElementOperatorStartsWith:
			if !strings.HasPrefix(value, p.text) {
				return false
			}
		case constants.ElementOperatorEndsWith:
			if !strings.HasSuffix(value, p.text) {
				return false
			}
		}
	}
	return true
}

func (n Node) text(attribute string) (string, bool) {
	switch attribute {
	case constants.ElementResourceID:
		return n.ResourceID, true
	case constants.ElementClassName:
		return n.ClassName, n.HasClassName
	case constants.ElementPackageName:
		return n.PackageName, n.HasPackageName
	case constants.ElementText:
		return n.Text, true
	case constants.ElementContentDescription:
		return n.ContentDescription, true
	}
	return "", false
}
func (n Node) boolean(attribute string) Boolean {
	switch attribute {
	case constants.ElementEnabled:
		return n.Enabled
	case constants.ElementClickable:
		return n.Clickable
	case constants.ElementLongClickable:
		return n.LongClickable
	case constants.ElementCheckable:
		return n.Checkable
	case constants.ElementChecked:
		return n.Checked
	case constants.ElementSelected:
		return n.Selected
	case constants.ElementScrollable:
		return n.Scrollable
	}
	return Boolean{}
}
