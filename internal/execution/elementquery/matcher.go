package elementquery

import (
	"context"
	"image"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type workspace struct {
	nodes     []Node
	clips     []image.Rectangle
	uncertain []bool
}

// Matcher owns the two resolved inputs and searches an immutable view.
type Matcher struct {
	operation   string
	containerID string
	keyword     string
}

func (m *Matcher) Match(ctx context.Context, view *Snapshot, display image.Rectangle) (result Result, err error) {
	defer func() {
		if cause := ctx.Err(); cause != nil {
			result = Result{}
			err = xerror.WithOperation("match_element", cause)
		}
	}()
	if m == nil || m.containerID == "" || m.keyword == "" {
		return Result{}, invalidSelection()
	}
	if display.Min != (image.Point{}) || display.Empty() {
		return Result{}, queryError("match_element", "display_invalid", constants.CommandInputUnsupported, "Android element search requires valid display bounds")
	}
	w, err := newWorkspace(ctx, view, display)
	if err != nil {
		return Result{}, err
	}
	container := -1
	for i := 1; i < len(w.nodes); i++ {
		if err := ctx.Err(); err != nil {
			return Result{}, xerror.WithOperation("find_container", err)
		}
		n := w.nodes[i]
		if n.ResourceID != m.containerID || w.clips[i].Empty() {
			continue
		}
		if w.uncertain[i] {
			return Result{}, queryError("match_element", constants.ElementContainerBoundsInvalid, constants.CommandFailed,
				"The selected container has invalid screen coordinates and cannot be searched or scrolled reliably.")
		}
		if !n.HasBounds {
			continue
		}
		if container >= 0 {
			return Result{}, ambiguous("container_ambiguous")
		}
		container = i
	}
	if container < 0 {
		return Result{}, queryError("match_element", "container_missing", constants.ElementContainerNotFound, "Android list container was not found")
	}
	result.Container = w.clips[container]
	selected, lastMatch := -1, -1
	// The closest later matching index is inside a node's subtree exactly when
	// that matching node has a matching descendant. No nested subtree rescans.
	for i := w.nodes[container].SubtreeEnd - 1; i > container; i-- {
		if err := ctx.Err(); err != nil {
			return Result{}, xerror.WithOperation("find_item", err)
		}
		n := w.nodes[i]
		if w.clips[i].Empty() || !(m.matches(n.Text) || m.matches(n.ContentDescription)) {
			continue
		}
		if w.uncertain[i] {
			return Result{}, queryError("match_element", constants.ElementTargetBoundsInvalid, constants.CommandFailed,
				"A matching element has invalid screen coordinates. Retry after the screen updates.")
		}
		if !n.HasBounds {
			continue
		}
		hasMatchingDescendant := lastMatch > i && lastMatch < n.SubtreeEnd
		if !hasMatchingDescendant {
			selected = i
		}
		lastMatch = i
	}
	if selected < 0 {
		return result, nil
	}
	bounds := w.clips[selected]
	if bounds.Min.X < 0 || bounds.Min.Y < 0 || bounds.Max.X > constants.MaxAndroidPixelCoordinate || bounds.Max.Y > constants.MaxAndroidPixelCoordinate {
		return Result{}, queryError("match_element", "target_geometry_invalid", constants.CommandInputUnsupported, "Android target bounds cannot be represented by this Runtime")
	}
	n := w.nodes[selected]
	result.Target = &Target{Bounds: bounds, X: bounds.Min.X + bounds.Dx()/2, Y: bounds.Min.Y + bounds.Dy()/2, Text: n.Text, ContentDescription: n.ContentDescription}
	return result, nil
}

func (m *Matcher) matches(value string) bool {
	if m.operation == constants.ElementOperatorEqual {
		return value == m.keyword
	}
	return strings.Contains(value, m.keyword)
}

func newWorkspace(ctx context.Context, view *Snapshot, display image.Rectangle) (*workspace, error) {
	invalid := func() error {
		return queryError("match_element", "snapshot_invalid", constants.CommandFailed, "Android UI hierarchy is invalid")
	}
	if view == nil || len(view.Nodes) == 0 || view.Nodes[0].Parent != -1 || view.Nodes[0].SubtreeEnd != len(view.Nodes) {
		return nil, invalid()
	}
	w := &workspace{
		nodes: view.Nodes, clips: make([]image.Rectangle, len(view.Nodes)),
		uncertain: make([]bool, len(view.Nodes)),
	}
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
		invalidBounds := node.InvalidBounds ||
			(node.HasBounds && (node.Bounds.Min.X > node.Bounds.Max.X || node.Bounds.Min.Y > node.Bounds.Max.Y))
		w.uncertain[index] = w.uncertain[node.Parent] || invalidBounds
		// Keep a conservative parent clip for matching metadata, never for action coordinates.
		if node.HasBounds && !invalidBounds {
			clip = clip.Intersect(node.Bounds)
		}
		w.clips[index] = clip
	}
	return w, nil
}

func ambiguous(reason string) error {
	return queryError("match_element", reason, constants.ElementAmbiguous, "Android element selection is ambiguous")
}
