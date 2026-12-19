package constants

type VariableScope string

const (
	VariableScopeFlow     VariableScope = "FLOW"
	VariableScopeRunGroup VariableScope = "RUN_GROUP"
	MaxVariableValueBytes               = 64 * 1024
	MaxVariablesPerScope                = 512
	MaxVariableScopeBytes               = 1024 * 1024
)

const (
	VariableOperationAssign    = "ASSIGN"
	VariableOperationConvert   = "CONVERT"
	VariableOperationCalculate = "CALCULATE"
	VariableOperationBuildText = "BUILD_TEXT"
	VariableOperatorAdd        = "ADD"
	VariableOperatorSubtract   = "SUBTRACT"
	VariableOperatorMultiply   = "MULTIPLY"
	VariableOperatorDivide     = "DIVIDE"
	VariableOperatorRemainder  = "REMAINDER"
	VariableTypeString         = "string"
	VariableTypeNumber         = "number"
	VariableTypeBoolean        = "boolean"
	VariableDecimalPattern     = `^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`
	VariableASCIIWhitespace    = " \t\r\n"
)
