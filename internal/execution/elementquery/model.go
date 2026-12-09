// Package elementquery matches resolved selectors against one immutable hierarchy.
package elementquery

import "image"

type Predicate struct {
	Attribute string `json:"attribute"`
	Operator  string `json:"operator"`
	InputKey  string `json:"inputKey"`
}

type Step struct {
	Relation   string      `json:"relation"`
	Predicates []Predicate `json:"predicates"`
}

type Query struct {
	Steps []Step `json:"steps"`
}

type TargetSelection struct {
	Kind  string `json:"kind"`
	Query *Query `json:"query,omitempty"`
}

// Selection is the shared selector portion of Find config; search belongs to its handler.
type Selection struct {
	Container   Query           `json:"container"`
	Item        Query           `json:"item"`
	Conditions  []Query         `json:"conditions"`
	Target      TargetSelection `json:"target"`
	MatchPolicy string          `json:"matchPolicy"`
}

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

// Result has a nil Target only after a valid container yielded no matching item.
type Result struct {
	Container image.Rectangle
	Target    *Target
}
