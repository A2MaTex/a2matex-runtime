package adb

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"io"
	"regexp"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// SelectorPoint resolves one resource ID on the current default display.
func (d *Dispatcher) SelectorPoint(ctx context.Context, serial, resourceID string) (TapCommand, error) {
	size, err := d.DefaultDisplaySize(ctx, serial)
	if err != nil {
		return TapCommand{}, err
	}
	data, err := d.readHierarchy(ctx, serial)
	if err != nil {
		return TapCommand{}, err
	}
	if err := ctx.Err(); err != nil {
		return TapCommand{}, xerror.WithOperation("resolve_selector", err)
	}
	point, err := findSelectorPoint(ctx, data, resourceID, size)
	return point, xerror.WithOperation("resolve_selector", err)
}

func (d *Dispatcher) readHierarchy(ctx context.Context, serial string) ([]byte, error) {
	directory := "/data/local/tmp/a2matex-" + rand.Text()
	filename := directory + "/window.xml"
	limit := constants.ProcessOutputLimitBytes
	if _, err := d.runDevice(ctx, serial, "create_hierarchy_directory", []string{"shell", "-T", "mkdir", "-m", "700", directory}, limit, 0); err != nil {
		return nil, err
	}
	defer d.removeHierarchy(ctx, serial, directory, filename)
	if _, err := d.runDevice(ctx, serial, "dump_hierarchy", []string{"shell", "-T", "uiautomator", "dump", filename}, limit, 0); err != nil {
		return nil, err
	}
	// exec-out keeps XML bytes intact. Only the generated path reaches the shell.
	result, err := d.runDevice(ctx, serial, "read_hierarchy", []string{"exec-out", "cat", filename}, constants.AndroidHierarchyMaxBytes, 0)
	if err != nil {
		return nil, err
	}
	if result.StdoutTruncated {
		return nil, xerror.WithOperation("read_hierarchy", hierarchyError("Android UI hierarchy exceeds the size limit"))
	}
	return result.Stdout, nil
}

func (d *Dispatcher) removeHierarchy(ctx context.Context, serial, directory, filename string) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, constants.AndroidHierarchyCleanup)
	defer cancel()
	limit := constants.ProcessOutputLimitBytes
	_, _ = d.runDevice(ctx, serial, "remove_hierarchy_file", []string{"shell", "-T", "rm", "-f", filename}, limit, 0)
	_, _ = d.runDevice(ctx, serial, "remove_hierarchy_directory", []string{"shell", "-T", "rmdir", directory}, limit, 0)
}

func hierarchyError(message string) error {
	return xerror.CommandError{Code: constants.CommandFailed, Message: message}
}

func findSelectorPoint(ctx context.Context, data []byte, resourceID string, size DisplaySize) (TapCommand, error) {
	match, err := parseHierarchy(ctx, data, resourceID)
	if err != nil {
		return TapCommand{}, err
	}
	if match.totalMatches > 1 {
		return TapCommand{}, hierarchyError("Android selector matches more than one node")
	}
	if match.totalMatches == 0 || !match.firstVisible {
		return TapCommand{}, hierarchyError("Android selector has no visible match")
	}
	return clippedCenter(match.bounds, size)
}

type hierarchyMatch struct {
	totalMatches   int
	visibleMatches int
	firstVisible   bool
	bounds         string
	text           string
}

type hierarchyElement struct {
	id, bounds, text string
	visible          bool
}

func parseHierarchy(ctx context.Context, data []byte, resourceID string) (hierarchyMatch, error) {
	var match hierarchyMatch
	visible := []bool{true}
	err := walkHierarchy(ctx, data, func(attributes []xml.Attr) error {
		node, err := hierarchyNode(attributes)
		if err != nil {
			return err
		}
		nodeVisible := node.visible && visible[len(visible)-1]
		visible = append(visible, nodeVisible)
		if node.id != resourceID {
			return nil
		}
		if match.totalMatches == 0 {
			match.firstVisible, match.bounds = nodeVisible, node.bounds
		}
		match.totalMatches = min(match.totalMatches+1, 2)
		if nodeVisible {
			match.visibleMatches = min(match.visibleMatches+1, 2)
			if match.visibleMatches == 1 {
				match.text = node.text
			} else {
				match.text = ""
			}
		}
		return nil
	}, func() { visible = visible[:len(visible)-1] })
	if err != nil {
		return hierarchyMatch{}, err
	}
	return match, nil
}

// walkHierarchy validates one full document. Attribute policy belongs to its consumer.
func walkHierarchy(ctx context.Context, data []byte, enter func([]xml.Attr) error, leave func()) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > constants.AndroidHierarchyMaxBytes || !utf8.Valid(data) {
		return hierarchyError("Android UI hierarchy is invalid")
	}
	parser := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	seenDeclaration, seenRoot := false, false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		token, err := parser.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return hierarchyError("Android UI hierarchy is invalid")
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if seenRoot || token.Name != (xml.Name{Local: "hierarchy"}) {
					return hierarchyError("Android UI hierarchy is invalid")
				}
				seenRoot = true
			} else {
				if token.Name != (xml.Name{Local: "node"}) {
					return hierarchyError("Android UI hierarchy is invalid")
				}
				if err := enter(token.Attr); err != nil {
					return err
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if depth > 0 {
				leave()
			}
		case xml.CharData:
			if len(bytes.TrimSpace(token)) > 0 {
				return hierarchyError("Android UI hierarchy is invalid")
			}
		case xml.Directive:
			return hierarchyError("Android UI hierarchy is invalid")
		case xml.ProcInst:
			if seenRoot || seenDeclaration || token.Target != "xml" {
				return hierarchyError("Android UI hierarchy is invalid")
			}
			seenDeclaration = true
		}
	}
	if !seenRoot || depth != 0 {
		return hierarchyError("Android UI hierarchy is invalid")
	}
	return ctx.Err()
}

func hierarchyNode(attributes []xml.Attr) (hierarchyElement, error) {
	var hasID, hasBounds, hasVisibility, hasText bool
	node := hierarchyElement{visible: true}
	for _, attribute := range attributes {
		if attribute.Name.Space != "" {
			continue
		}
		switch attribute.Name.Local {
		case "resource-id":
			if hasID {
				return hierarchyElement{}, hierarchyError("Android UI hierarchy is invalid")
			}
			node.id, hasID = attribute.Value, true
		case "bounds":
			if hasBounds {
				return hierarchyElement{}, hierarchyError("Android UI hierarchy is invalid")
			}
			node.bounds, hasBounds = attribute.Value, true
		case "visible-to-user":
			if hasVisibility || (attribute.Value != "true" && attribute.Value != "false") {
				return hierarchyElement{}, hierarchyError("Android UI hierarchy is invalid")
			}
			node.visible, hasVisibility = attribute.Value == "true", true
		case "text":
			if hasText {
				return hierarchyElement{}, hierarchyError("Android UI hierarchy is invalid")
			}
			node.text, hasText = attribute.Value, true
		}
	}
	return node, nil
}

var nodeBounds = regexp.MustCompile(`^\[(-?[0-9]+),(-?[0-9]+)\]\[(-?[0-9]+),(-?[0-9]+)\]$`)

func clippedCenter(bounds string, size DisplaySize) (TapCommand, error) {
	rectangle, err := parseNodeBounds(bounds)
	if err == nil {
		left, top := max(0, rectangle.Min.X), max(0, rectangle.Min.Y)
		right, bottom := min(size.Width, rectangle.Max.X), min(size.Height, rectangle.Max.Y)
		if left < right && top < bottom {
			return TapCommand{X: left + (right-left)/2, Y: top + (bottom-top)/2}, nil
		}
	}
	return TapCommand{}, hierarchyError("Android selector has invalid bounds")
}
