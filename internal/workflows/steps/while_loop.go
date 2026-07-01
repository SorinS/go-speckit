// Package steps holds the built-in workflow step implementations. Each step
// self-registers with the workflows step registry from its init() function.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/while_loop/__init__.py from the Python
// spec-kit CLI: the "while" step, which repeats nested steps while a condition
// is truthy.
package steps

import (
	"fmt"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// whileTypeKey is the type: value the while step declares in workflow YAML.
// Mirrors Python WhileStep.type_key.
const whileTypeKey = "while"

// WhileStep repeats nested steps while a condition is truthy.
//
// The condition is evaluated *before* each iteration. If it is falsy on the
// first check, the body never runs. "max_iterations" is an optional safety cap
// (defaults to 10 when omitted). Ported from Python WhileStep.
type WhileStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("while"). Mirrors WhileStep.type_key.
func (WhileStep) TypeKey() string {
	return whileTypeKey
}

// Execute evaluates the condition and, when truthy, hands the nested steps back
// to the engine as the next steps to run; otherwise it completes without
// nested steps. The output records the condition result, the resolved
// max_iterations cap, and the loop type. Ports WhileStep.execute.
func (WhileStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	condition, ok := config["condition"]
	if !ok {
		condition = false
	}

	maxIterations, ok := config["max_iterations"]
	if !ok || maxIterations == nil {
		maxIterations = 10
	}

	nestedSteps := whileNestedSteps(config["steps"])

	result, err := expressions.EvaluateCondition(condition, ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	if result {
		return workflows.StepResult{
			Status: workflows.StepStatusCompleted,
			Output: map[string]any{
				"condition_result": true,
				"max_iterations":   maxIterations,
				"loop_type":        "while",
			},
			NextSteps: nestedSteps,
		}, nil
	}

	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: map[string]any{
			"condition_result": false,
			"max_iterations":   maxIterations,
			"loop_type":        "while",
		},
	}, nil
}

// Validate checks the while configuration: it requires the base "id" field plus
// a "condition", enforces that "max_iterations" (when present) is a non-bool
// integer >= 1, and that "steps" (when present) is a list. Ports
// WhileStep.validate.
func (s WhileStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)

	if _, ok := config["condition"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"While step %s is missing 'condition' field.",
			whileRepr(config["id"], "?"),
		))
	}

	if maxIter, ok := config["max_iterations"]; ok && maxIter != nil {
		// bool is a subclass of int in Python, so max_iterations: true would
		// otherwise slip through; reject bools explicitly so it is a type error
		// rather than a silent single iteration.
		if n, isInt := whileAsInt(maxIter); !isInt || n < 1 {
			errors = append(errors, fmt.Sprintf(
				"While step %s: 'max_iterations' must be an integer >= 1.",
				whileRepr(config["id"], "?"),
			))
		}
	}

	if nested, ok := config["steps"]; ok {
		if _, isList := nested.([]any); !isList {
			errors = append(errors, fmt.Sprintf(
				"While step %s: 'steps' must be a list.",
				whileRepr(config["id"], "?"),
			))
		}
	}

	return errors
}

// whileNestedSteps mirrors Python's config.get("steps", []): it coerces the
// nested-steps value into the []map[string]any the engine expects as next
// steps. Non-list values and non-mapping elements yield an empty template
// (validate already flags malformed configs).
func whileNestedSteps(value any) []map[string]any {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, elem := range list {
		if m, ok := elem.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// whileAsInt reports whether v is a Python int (not a bool) and returns its
// value. YAML integers decode to int/int64; a bool is rejected to match the
// Python isinstance(max_iter, bool) guard.
func whileAsInt(v any) (int64, bool) {
	switch t := v.(type) {
	case bool:
		return 0, false
	case int:
		return int64(t), true
	case int8:
		return int64(t), true
	case int16:
		return int64(t), true
	case int32:
		return int64(t), true
	case int64:
		return t, true
	case uint:
		return int64(t), true
	case uint8:
		return int64(t), true
	case uint16:
		return int64(t), true
	case uint32:
		return int64(t), true
	case uint64:
		return int64(t), true
	default:
		return 0, false
	}
}

// whileRepr mirrors Python's `config.get(key, default)!r` used in the error
// strings: it returns the repr() of value, falling back to the repr of the
// given default when value is absent (nil).
func whileRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	return whilePyRepr(value)
}

// whilePyRepr mirrors Python repr(v) for the scalar types a YAML load produces.
func whilePyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + t + "'"
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", t)
	}
}

func init() {
	workflows.RegisterStep(whileTypeKey, func() workflows.StepBase {
		return &WhileStep{}
	})
}
