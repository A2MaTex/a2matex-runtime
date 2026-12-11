// Package elementquery finds keyword matches against one immutable hierarchy.
package elementquery

import "image"

// Boolean distinguishes a missing XML attribute from explicit false.
type Boolean struct {
	Known bool
	Value bool
}

// Node stores preorder structure, not an Android handle or durable node identity.
type Node struct {
	Parent             int
	SubtreeEnd         int
	Bounds             image.Rectangle
	HasBounds          bool
	InvalidBounds      bool // Retain metadata when Android exposes unusable coordinates.
	Visible            bool
	ResourceID         string
	ClassName          string
	HasClassName       bool
	PackageName        string
	HasPackageName     bool
	Text               string
	ContentDescription string
	Enabled            Boolean
	Clickable          Boolean
	LongClickable      Boolean
	Checkable          Boolean
	Checked            Boolean
	Selected           Boolean
	Scrollable         Boolean
}

// Snapshot is parser-owned. Callers must not mutate Nodes during matching.
// Node zero is the synthetic root; subtree ends are exclusive.
type Snapshot struct {
	Nodes []Node
}

type Target struct {
	Bounds             image.Rectangle
	X                  int
	Y                  int
	Text               string
	ContentDescription string
}

// Result has a nil Target only after a valid container yielded no matching element.
type Result struct {
	Container image.Rectangle
	Target    *Target
}
