package constants

const (
	NodeSuccessPort      = "success"
	NodeErrorPort        = "error"
	EndNodeType          = "flow.end"
	SwitchNodeType       = "flow.switch"
	SetVariableNodeType  = "flow.set_variable"
	WaitVariableNodeType = "flow.wait_variable"
	LogNodeType          = "utility.log"
)

const RuntimeIRControlledLoopMinimumVersion = "0.2.0"
const RuntimeIRPostDelayMinimumVersion = "0.3.0"
const RuntimeIRVariableOperationsMinimumVersion = "0.5.0"
const RuntimeIRVariableAssignmentMinimumVersion = "0.1.0"
const RuntimeIRDynamicTargetingMinimumVersion = "0.4.0"
const RuntimeIRPublisherMessagesMinimumVersion = "0.3.0"
const MaxNodeMessageUTF8Bytes = 1024
const MaxNodePostDelayMS int64 = 300_000

const (
	RuntimeIRMaxNodes            = 500
	RuntimeIRMaxEdges            = 1_000
	RuntimeIRMaxFields           = 100
	RunRequestMaxContentBytes    = 4 * 1024 * 1024
	MaxWorkflowStringBound       = 10_000
	MaxSafeInteger               = 9_007_199_254_740_991
	MaxSwitchRules               = 32
	WorkflowIdentifierMaxUTF16   = 100
	RuntimeDiagnosticPathPattern = `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
	WorkflowFieldNamePattern     = `^[a-z][a-zA-Z0-9]{0,99}$`
	VariableNamePattern          = `^[A-Za-z_][A-Za-z0-9_]{0,99}$`
	RuntimeCodePattern           = `^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`
	RuntimeVersionPattern        = `^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`
	RuntimeCodeMaxLength         = 255
	ValidationFailed             = "VALIDATION_FAILED"
	RuntimeIncompatible          = "RUNTIME_INCOMPATIBLE"
	InputSourceLiteral           = "LITERAL"
	InputSourceWorkflowInput     = "WORKFLOW_INPUT"
	InputSourceNodeOutput        = "NODE_OUTPUT"
	InputSourceFlowVariable      = "FLOW_VARIABLE"
	InputSourceGlobalVariable    = "GLOBAL_VARIABLE"
	ErrorPolicyStop              = "STOP"
	ErrorPolicyErrorBranch       = "ERROR_BRANCH"
)
