package editorgraph

import "github.com/A2MaTex/a2matex-runtime/internal/execution/ir"

type ErrorPolicy = string

const (
	ErrorPolicyStop        ErrorPolicy = "STOP"
	ErrorPolicyErrorBranch ErrorPolicy = "ERROR_BRANCH"
)

type JSONObject = ir.Object

type RetryPolicy struct {
	MaxAttempts *int64 `json:"maxAttempts,omitempty"`
	DelayMS     *int64 `json:"delayMs,omitempty"`
}

type Node struct {
	Messages    *ir.NodeMessages `json:"messages,omitempty"`
	TimeoutMS   *int64           `json:"timeoutMs,omitempty"`
	PostDelayMS *int64           `json:"postDelayMs,omitempty"`
	RetryPolicy *RetryPolicy     `json:"retryPolicy,omitempty"`
	ID          string           `json:"id"`
	Type        string           `json:"type"`
	Config      JSONObject       `json:"config"`
	Bindings    JSONObject       `json:"bindings"`
	ErrorPolicy ErrorPolicy      `json:"errorPolicy"`
	Editor      JSONObject       `json:"editor"`
}

type Edge = ir.Edge

type Graph struct {
	SchemaVersion int64  `json:"schemaVersion"`
	EntryNodeID   string `json:"entryNodeId"`
	Nodes         []Node `json:"nodes"`
	Edges         []Edge `json:"edges"`
}
