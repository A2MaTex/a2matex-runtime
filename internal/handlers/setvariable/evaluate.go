package setvariable

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

var decimalNumber = regexp.MustCompile(constants.VariableDecimalPattern)

// Evaluate returns one owned candidate. It does not read or write execution state.
func Evaluate(ctx context.Context, config *variableoperation.Config, resolved ir.Object) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("evaluate_variable_operation", err)
	}
	if !config.Valid() {
		return nil, operationError("config_invalid", "Set Variable configuration is invalid")
	}
	inputs := config.Inputs()
	if len(resolved) != len(inputs) {
		return nil, operationError("input_keys_invalid", "Set Variable values must match the selected operation")
	}
	values := make([]any, 0, len(inputs))
	for index, input := range inputs {
		if err := ctx.Err(); err != nil {
			return nil, xerror.WithOperation("evaluate_variable_operation", err)
		}
		raw, present := resolved[input.Key]
		if !present {
			return nil, operationError("input_keys_invalid", "A required Set Variable value is missing")
		}
		if len(raw) > constants.MaxVariableValueBytes {
			return nil, operationError("value_budget_exceeded", "Variable value exceeds the size limit")
		}
		if !variableoperation.ValidValue(raw, input.Numeric) {
			if input.Numeric {
				return nil, operationError("operand_type_invalid", fmt.Sprintf("Calculation value %d must be a Number", index+1))
			}
			return nil, operationError("scalar_invalid", "Variable value must be valid text, a finite number or a boolean")
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, operationError("scalar_invalid", "Variable value is invalid")
		}
		values = append(values, value)
	}
	var candidate any
	switch config.Operation {
	case constants.VariableOperationAssign:
		candidate = values[0]
	case constants.VariableOperationConvert:
		var err error
		candidate, err = convert(values[0], config.TargetType)
		if err != nil {
			return nil, err
		}
	case constants.VariableOperationCalculate:
		result := values[0].(float64) // Numeric inputs were validated before decoding.
		for index, step := range config.Steps {
			if err := ctx.Err(); err != nil {
				return nil, xerror.WithOperation("evaluate_variable_operation", err)
			}
			operand := values[index+1].(float64)
			if (step.Operator == constants.VariableOperatorDivide || step.Operator == constants.VariableOperatorRemainder) && operand == 0 {
				return nil, operationError("zero_divisor", fmt.Sprintf("Calculation step %d cannot divide by zero", index+1))
			}
			switch step.Operator {
			case constants.VariableOperatorAdd:
				result += operand
			case constants.VariableOperatorSubtract:
				result -= operand
			case constants.VariableOperatorMultiply:
				result *= operand
			case constants.VariableOperatorDivide:
				result /= operand
			case constants.VariableOperatorRemainder:
				result = math.Mod(result, operand)
			}
			if math.IsInf(result, 0) || math.IsNaN(result) {
				return nil, operationError("non_finite_result", fmt.Sprintf("Calculation step %d must produce a finite Number", index+1))
			}
		}
		candidate = result
	case constants.VariableOperationBuildText:
		var joined strings.Builder
		encodedBytes := len(`""`)
		for _, value := range values {
			if err := ctx.Err(); err != nil {
				return nil, xerror.WithOperation("evaluate_variable_operation", err)
			}
			text := scalarText(value)
			encoded, err := json.Marshal(text)
			if err != nil {
				return nil, operationError("scalar_invalid", "Cannot build text from this value")
			}
			encodedBytes += len(encoded) - len(`""`)
			if encodedBytes > constants.MaxVariableValueBytes {
				return nil, operationError("value_budget_exceeded", "Variable value exceeds the size limit")
			}
			joined.WriteString(text)
		}
		candidate = joined.String()
	}
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation("evaluate_variable_operation", err)
	}
	encoded, err := json.Marshal(candidate)
	if err != nil || len(encoded) > constants.MaxVariableValueBytes {
		return nil, operationError("value_budget_exceeded", "Variable value exceeds the size limit")
	}
	return encoded, nil
}

func convert(value any, target string) (any, error) {
	switch target {
	case constants.VariableTypeString:
		return scalarText(value), nil
	case constants.VariableTypeNumber:
		if number, ok := value.(float64); ok {
			return number, nil
		}
		if text, ok := value.(string); ok {
			text = strings.Trim(text, constants.VariableASCIIWhitespace)
			if decimalNumber.MatchString(text) {
				number, err := strconv.ParseFloat(text, 64)
				if (err == nil || number == 0) && !math.IsInf(number, 0) && !math.IsNaN(number) {
					return number, nil
				}
			}
		}
		return nil, operationError("conversion_invalid", "Cannot convert value to Number")
	case constants.VariableTypeBoolean:
		if boolean, ok := value.(bool); ok {
			return boolean, nil
		}
		if text, ok := value.(string); ok {
			switch strings.ToLower(strings.Trim(text, constants.VariableASCIIWhitespace)) {
			case "true":
				return true, nil
			case "false":
				return false, nil
			}
		}
		return nil, operationError("conversion_invalid", "Cannot convert value to Boolean")
	default:
		return nil, operationError("config_invalid", "Choose a supported conversion type")
	}
}

func scalarText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if number, ok := value.(float64); ok && number == 0 {
		return "0"
	}
	// Only validated finite numbers and booleans reach this formatter.
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func operationError(reason, message string) error {
	return &xerror.OperationError{Operation: "evaluate_variable_operation", Detail: reason,
		Err: xerror.CommandError{Code: constants.CommandInputUnsupported, Message: message}}
}
