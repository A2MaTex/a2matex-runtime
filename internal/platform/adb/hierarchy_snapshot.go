package adb

import (
	"context"
	"encoding/xml"
	"image"
	"strconv"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ParseHierarchySnapshot builds one complete Find view without accessing a device.
func ParseHierarchySnapshot(ctx context.Context, data []byte) (*elementquery.Snapshot, error) {
	view := &elementquery.Snapshot{Nodes: []elementquery.Node{{Parent: -1, Visible: true}}}
	stack := []int{0}
	err := walkHierarchy(ctx, data, func(attributes []xml.Attr) error {
		node, err := snapshotNode(attributes)
		if err != nil {
			return err
		}
		node.Parent = stack[len(stack)-1]
		node.Visible = node.Visible && view.Nodes[node.Parent].Visible
		stack = append(stack, len(view.Nodes))
		view.Nodes = append(view.Nodes, node)
		return nil
	}, func() {
		index := stack[len(stack)-1]
		view.Nodes[index].SubtreeEnd = len(view.Nodes)
		stack = stack[:len(stack)-1]
	})
	if err != nil {
		return nil, xerror.WithOperation("parse_hierarchy", err)
	}
	view.Nodes[0].SubtreeEnd = len(view.Nodes)
	return view, nil
}

func snapshotNode(attributes []xml.Attr) (elementquery.Node, error) {
	basic, err := hierarchyNode(attributes)
	if err != nil {
		return elementquery.Node{}, err
	}
	node := elementquery.Node{ResourceID: basic.id, Text: basic.text, Visible: basic.visible}
	hasDescription := false
	invalid := func() (elementquery.Node, error) {
		return elementquery.Node{}, hierarchyError("Android UI hierarchy is invalid")
	}
	for _, attribute := range attributes {
		if attribute.Name.Space != "" {
			continue
		}
		var state *elementquery.Boolean
		switch attribute.Name.Local {
		case "bounds":
			node.Bounds, err = parseNodeBounds(attribute.Value)
			if err != nil {
				return elementquery.Node{}, err
			}
			node.HasBounds = true
		case "class":
			if node.HasClassName {
				return invalid()
			}
			node.ClassName, node.HasClassName = attribute.Value, true
		case "package":
			if node.HasPackageName {
				return invalid()
			}
			node.PackageName, node.HasPackageName = attribute.Value, true
		case "content-desc":
			if hasDescription {
				return invalid()
			}
			node.ContentDescription, hasDescription = attribute.Value, true
		case "enabled":
			state = &node.Enabled
		case "clickable":
			state = &node.Clickable
		case "long-clickable":
			state = &node.LongClickable
		case "checkable":
			state = &node.Checkable
		case "checked":
			state = &node.Checked
		case "selected":
			state = &node.Selected
		case "scrollable":
			state = &node.Scrollable
		}
		if state != nil {
			if state.Known || (attribute.Value != "true" && attribute.Value != "false") {
				return invalid()
			}
			*state = elementquery.Boolean{Known: true, Value: attribute.Value == "true"}
		}
	}
	return node, nil
}

func parseNodeBounds(raw string) (image.Rectangle, error) {
	parts := nodeBounds.FindStringSubmatch(raw)
	if parts == nil {
		return image.Rectangle{}, hierarchyError("Android UI hierarchy has invalid bounds")
	}
	var coordinates [4]int
	for i, value := range parts[1:] {
		number, err := strconv.ParseInt(value, 10, 32)
		if err != nil {
			return image.Rectangle{}, hierarchyError("Android UI hierarchy has invalid bounds")
		}
		coordinates[i] = int(number)
	}
	bounds := image.Rectangle{Min: image.Point{X: coordinates[0], Y: coordinates[1]}, Max: image.Point{X: coordinates[2], Y: coordinates[3]}}
	if bounds.Min.X > bounds.Max.X || bounds.Min.Y > bounds.Max.Y {
		return image.Rectangle{}, hierarchyError("Android UI hierarchy has invalid bounds")
	}
	return bounds, nil
}

// HierarchyCapture is one fresh observation; display and hierarchy reads are sequential.
type HierarchyCapture struct {
	Snapshot *elementquery.Snapshot
	Display  image.Rectangle
}

// CaptureHierarchy reads current dimensions and a complete bounded hierarchy, without acting.
func (d *Dispatcher) CaptureHierarchy(ctx context.Context, serial string) (HierarchyCapture, error) {
	const operation = "capture_hierarchy"
	if err := ctx.Err(); err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	if _, err := checkDispatchContext(ctx, serial); err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	size, err := d.DefaultDisplaySize(ctx, serial)
	if err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	data, err := d.readHierarchy(ctx, serial)
	if err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	view, err := ParseHierarchySnapshot(ctx, data)
	if err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	if err := ctx.Err(); err != nil {
		return HierarchyCapture{}, xerror.WithOperation(operation, err)
	}
	return HierarchyCapture{Snapshot: view, Display: image.Rect(0, 0, size.Width, size.Height)}, nil
}
