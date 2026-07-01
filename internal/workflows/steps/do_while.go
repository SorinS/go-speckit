// Package steps holds the built-in workflow step implementations. Each step
// self-registers with the workflows step registry from its init() function.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/do_while/__init__.py from the Python
// spec-kit CLI: the "do-while" step, which executes nested steps at least once
// and then repeats while a condition is truthy.
package steps

import (
	"fmt"

	"github.com/sorins/go-speckit/internal/workflows"
)

// doWhileTypeKey is the type: value the do-while step declares in workflow YAML.
// Mirrors Python DoWhileStep.type_key.
const doWhileTypeKey = "do-while"

// DoWhileStep executes nested steps at least once, then repeats while a
// condition is truthy.
//
// Unlike the "while" step, the first invocation always hands the nested steps
// back to the engine for execution; the engine re-evaluates the config's
// "condition" after each iteration to decide whether to loop again.
// "max_iterations" is an optional safety cap (defaults to 10 when omitted).
// Ported from Python DoWhileStep.
type DoWhileStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("do-while"). Mirrors
// DoWhileStep.type_key.
func (DoWhileStep) TypeKey() string {
	return doWhileTypeKey
}

// Execute always returns the nested steps for execution (the body runs at least
// once); the engine layer evaluates "condition" after each iteration to decide
// whether to loop. The output records the raw condition, the resolved
// max_iterations cap, and the loop type. Ports DoWhileStep.execute.
func (DoWhileStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	maxIterations, ok := config["max_iterations"]
	if !ok || maxIterations == nil {
		maxIterations = 10
	}

	nestedSteps := doWhileNestedSteps(config["steps"])

	condition, ok := config["condition"]
	if !ok {
		condition = "false"
	}

	// Always execute body at least once; the engine layer evaluates
	// `condition` after each iteration to decide whether to loop.
	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: map[string]any{
			"condition":      condition,
			"max_iterations": maxIterations,
			"loop_type":      "do-while",
		},
		NextSteps: nestedSteps,
	}, nil
}

// Validate checks the do-while configuration: it requires the base "id" field
// plus a "condition", enforces that "max_iterations" (when present) is a
// non-bool integer >= 1, and that "steps" (when present) is a list. Ports
// DoWhileStep.validate.
func (s DoWhileStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)

	if _, ok := config["condition"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"Do-while step %s is missing 'condition' field.",
			doWhileRepr(config["id"], "?"),
		))
	}

	if maxIter, ok := config["max_iterations"]; ok && maxIter != nil {
		// bool is a subclass of int in Python, so max_iterations: true would
		// otherwise slip through; reject bools explicitly so it is a type error
		// rather than a silent single iteration.
		if n, isInt := doWhileAsInt(maxIter); !isInt || n < 1 {
			errors = append(errors, fmt.Sprintf(
				"Do-while step %s: 'max_iterations' must be an integer >= 1.",
				doWhileRepr(config["id"], "?"),
			))
		}
	}

	if nested, ok := config["steps"]; ok {
		if _, isList := nested.([]any); !isList {
			errors = append(errors, fmt.Sprintf(
				"Do-while step %s: 'steps' must be a list.",
				doWhileRepr(config["id"], "?"),
			))
		}
	}

	return errors
}

// doWhileNestedSteps mirrors Python's config.get("steps", []): it coerces the
// nested-steps value into the []map[string]any the engine expects as next
// steps. Non-list values and non-mapping elements yield an empty template
// (validate already flags malformed configs).
func doWhileNestedSteps(value any) []map[string]any {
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

// doWhileAsInt reports whether v is a Python int (not a bool) and returns its
// value. YAML integers decode to int/int64; a bool is rejected to match the
// Python isinstance(max_iter, bool) guard.
func doWhileAsInt(v any) (int64, bool) {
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

// doWhileRepr mirrors Python's `config.get(key, default)!r` used in the error
// strings: it returns the repr() of value, falling back to the repr of the
// given default when value is absent (nil).
func doWhileRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	return doWhilePyRepr(value)
}

// doWhilePyRepr mirrors Python repr(v) for the scalar types a YAML load
// produces.
func doWhilePyRepr(v any) string {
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
	workflows.RegisterStep(doWhileTypeKey, func() workflows.StepBase {
		return &DoWhileStep{}
	})
}
