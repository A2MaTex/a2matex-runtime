package topology

import (
	"context"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/editorgraph"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type Result struct {
	Diagnostics []validation.Diagnostic
	Continue    bool
	HasCycle    bool
}

type indexedEdge struct {
	edge  ir.Edge
	index int
}

type Node struct{ ID, Type string }

type View struct {
	EntryNodeID string
	Nodes       []Node
	Edges       []ir.Edge
}

func Validate(graph *editorgraph.Graph) Result {
	view := View{EntryNodeID: graph.EntryNodeID, Edges: graph.Edges}
	for _, node := range graph.Nodes {
		view.Nodes = append(view.Nodes, Node{ID: node.ID, Type: node.Type})
	}
	result, _ := ValidateView(context.Background(), view)
	return result
}

func ValidateView(ctx context.Context, graph View) (Result, error) {
	var diagnostics []validation.Diagnostic
	if len(graph.Nodes) > validation.EditorGraphMaxNodes {
		diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeGraphNodeLimitExceeded, validation.Path{"nodes"}, "", ""))
	}
	if len(graph.Edges) > validation.EditorGraphMaxEdges {
		diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeGraphEdgeLimitExceeded, validation.Path{"edges"}, "", ""))
	}
	if len(diagnostics) > 0 {
		return Result{Diagnostics: diagnostics, Continue: false}, ctx.Err()
	}

	nodeByID := make(map[string]Node, len(graph.Nodes))
	uniqueNodeIDs := make([]string, 0, len(graph.Nodes))
	for index, node := range graph.Nodes {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if _, exists := nodeByID[node.ID]; exists {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeNodeIDDuplicated,
				validation.Path{"nodes", index, "id"},
				node.ID,
				"",
			))
			continue
		}
		nodeByID[node.ID] = node
		uniqueNodeIDs = append(uniqueNodeIDs, node.ID)
	}

	edgeIDs := make(map[string]struct{}, len(graph.Edges))
	for index, edge := range graph.Edges {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if _, exists := edgeIDs[edge.ID]; exists {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeEdgeIDDuplicated,
				validation.Path{"edges", index, "id"},
				"",
				edge.ID,
			))
			continue
		}
		edgeIDs[edge.ID] = struct{}{}
	}

	var startNode *Node
	startCount := 0
	for index := range graph.Nodes {
		if graph.Nodes[index].Type == "flow.start" {
			startNode = &graph.Nodes[index]
			startCount++
		}
	}
	if startCount != 1 {
		diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeStartNodeCountInvalid, validation.Path{"nodes"}, "", ""))
		startNode = nil
	}
	if startNode == nil || graph.EntryNodeID != startNode.ID {
		diagnostics = append(diagnostics, validation.NewDiagnostic(
			validation.CodeEntryNodeInvalid,
			validation.Path{"entryNodeId"},
			graph.EntryNodeID,
			"",
		))
	}

	adjacency := make(map[string][]indexedEdge, len(nodeByID))
	for _, nodeID := range uniqueNodeIDs {
		adjacency[nodeID] = nil
	}
	for index, edge := range graph.Edges {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		source, sourceExists := nodeByID[edge.SourceNodeID]
		target, targetExists := nodeByID[edge.TargetNodeID]
		if !sourceExists {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeEdgeSourceNodeNotFound,
				validation.Path{"edges", index, "sourceNodeId"},
				edge.SourceNodeID,
				edge.ID,
			))
		}
		if !targetExists {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeEdgeTargetNodeNotFound,
				validation.Path{"edges", index, "targetNodeId"},
				edge.TargetNodeID,
				edge.ID,
			))
		}
		if sourceExists && source.Type == "flow.end" {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeEndNodeHasOutgoingEdge,
				validation.Path{"edges", index, "sourceNodeId"},
				source.ID,
				edge.ID,
			))
		}
		if sourceExists && targetExists {
			adjacency[source.ID] = append(adjacency[source.ID], indexedEdge{edge: edge, index: index})
			if source.ID == target.ID {
				diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeGraphCycleDetected, validation.Path{"edges", index}, target.ID, edge.ID))
			}
		}
		if targetExists && target.Type == "flow.start" {
			diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeStartNodeHasIncomingEdge, validation.Path{"edges", index, "targetNodeId"}, target.ID, edge.ID))
		}
	}

	reachable := make(map[string]struct{}, len(nodeByID))
	if startNode != nil {
		pending := []string{startNode.ID}
		for len(pending) > 0 {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			last := len(pending) - 1
			nodeID := pending[last]
			pending = pending[:last]
			if _, visited := reachable[nodeID]; visited {
				continue
			}
			reachable[nodeID] = struct{}{}
			for _, edge := range adjacency[nodeID] {
				pending = append(pending, edge.edge.TargetNodeID)
			}
		}
	}
	for index, node := range graph.Nodes {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if _, ok := reachable[node.ID]; !ok {
			diagnostics = append(diagnostics, validation.NewDiagnostic(
				validation.CodeNodeUnreachable,
				validation.Path{"nodes", index},
				node.ID,
				"",
			))
		}
	}
	reachableEnd := false
	for _, node := range graph.Nodes {
		_, isReachable := reachable[node.ID]
		if node.Type == "flow.end" && isReachable {
			reachableEnd = true
			break
		}
	}
	if !reachableEnd {
		diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeEndNodeUnreachable, validation.Path{"nodes"}, "", ""))
	}

	cycles, err := cycleEdges(ctx, uniqueNodeIDs, nodeByID, adjacency, true)
	if err != nil {
		return Result{}, err
	}
	for _, edge := range cycles {
		diagnostics = append(diagnostics, validation.NewDiagnostic(validation.CodeGraphCycleDetected, validation.Path{"edges", edge.index}, edge.edge.TargetNodeID, edge.edge.ID))
	}
	allCycles, err := cycleEdges(ctx, uniqueNodeIDs, nodeByID, adjacency, false)
	return Result{Diagnostics: diagnostics, Continue: true, HasCycle: len(allCycles) > 0}, err
}

type visitState uint8

const (
	visiting visitState = iota + 1
	visited
)

type frame struct {
	nodeID   string
	nextEdge int
}

func cycleEdges(ctx context.Context, nodeIDs []string, nodes map[string]Node, adjacency map[string][]indexedEdge, excludeSwitches bool) ([]indexedEdge, error) {
	states := make(map[string]visitState, len(nodeIDs))
	var backEdges []indexedEdge
	for _, root := range nodeIDs {
		if states[root] != 0 || (excludeSwitches && nodes[root].Type == constants.SwitchNodeType) {
			continue
		}
		states[root] = visiting
		stack := []frame{{nodeID: root}}
		for len(stack) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			current := &stack[len(stack)-1]
			edges := adjacency[current.nodeID]
			if current.nextEdge >= len(edges) {
				states[current.nodeID] = visited
				stack = stack[:len(stack)-1]
				continue
			}
			edge := edges[current.nextEdge]
			current.nextEdge++
			// Direct self-edges were diagnosed once in the explicit edge pass.
			if excludeSwitches && (edge.edge.SourceNodeID == edge.edge.TargetNodeID || nodes[edge.edge.TargetNodeID].Type == constants.SwitchNodeType) {
				continue
			}
			switch states[edge.edge.TargetNodeID] {
			case visiting:
				backEdges = append(backEdges, edge)
			case 0:
				states[edge.edge.TargetNodeID] = visiting
				stack = append(stack, frame{nodeID: edge.edge.TargetNodeID})
			}
		}
	}
	return backEdges, ctx.Err()
}
