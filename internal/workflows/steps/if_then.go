// This file is a faithful Go port of
// src/specify_cli/workflows/steps/if_then/__init__.py from the Python spec-kit
// CLI: the "if" step, conditional branching between inline then/else step
// arrays.
package steps

import (
	"fmt"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// ifThenTypeKey is the type: value the if/then/else step declares in workflow
// YAML. Mirrors Python IfThenStep.type_key.
const ifThenTypeKey = "if"

// IfThenStep branches based on a boolean condition expression.
//
// Both then: and else: contain inline step arrays — full step definitions, not
// ID references. Ported from Python IfThenStep.
type IfThenStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("if"). Mirrors IfThenStep.type_key.
func (IfThenStep) TypeKey() string {
	return ifThenTypeKey
}

// Execute evaluates the condition and returns the then: branch when it is
// truthy, otherwise the else: branch, as the engine's next steps. Mirrors
// Python IfThenStep.execute.
func (IfThenStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	// config.get("condition", False)
	condition, ok := config["condition"]
	if !ok {
		condition = false
	}

	result, err := expressions.EvaluateCondition(condition, ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	var branch any
	if result {
		branch = config["then"]
	} else {
		branch = config["else"]
	}

	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: map[string]any{
			"condition_result": result,
		},
		NextSteps: ifThenToStepList(branch),
	}, nil
}

// Validate checks the if configuration: the base "id" field plus a required
// "condition" and "then", that "then" is a list, and that any non-empty "else"
// is a list. Ports IfThenStep.validate.
func (s IfThenStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	idRepr := ifThenRepr(config["id"], "?")

	if _, ok := config["condition"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"If step %s is missing 'condition' field.", idRepr))
	}

	if _, ok := config["then"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"If step %s is missing 'then' field.", idRepr))
	}

	// then_branch = config.get("then", []); must be a list.
	if thenBranch, ok := config["then"]; ok {
		if !ifThenIsList(thenBranch) {
			errors = append(errors, fmt.Sprintf(
				"If step %s: 'then' must be a list of steps.", idRepr))
		}
	}

	// else_branch = config.get("else", []); if truthy and not a list, error.
	if elseBranch, ok := config["else"]; ok {
		if ifThenTruthy(elseBranch) && !ifThenIsList(elseBranch) {
			errors = append(errors, fmt.Sprintf(
				"If step %s: 'else' must be a list of steps.", idRepr))
		}
	}

	return errors
}

// ifThenIsList reports whether v is a YAML sequence (Python isinstance(v, list)).
func ifThenIsList(v any) bool {
	_, ok := v.([]any)
	return ok
}

// ifThenTruthy mirrors Python bool(v) for the branch value in validate, so that
// an empty or absent else: (None or []) is skipped while a non-empty mapping or
// scalar triggers the "must be a list" check.
func ifThenTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case map[any]any:
		return len(t) > 0
	default:
		return true
	}
}

// ifThenToStepList converts a branch (then:/else:) into the engine's
// []map[string]any representation, skipping any non-mapping elements. A missing
// or non-list branch yields an empty list, matching Python's default of
// config.get("then"/"else", []).
func ifThenToStepList(v any) []map[string]any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		switch m := e.(type) {
		case map[string]any:
			out = append(out, m)
		case map[any]any:
			converted := make(map[string]any, len(m))
			for k, val := range m {
				converted[fmt.Sprintf("%v", k)] = val
			}
			out = append(out, converted)
		}
	}
	return out
}

// ifThenRepr mirrors Python's `config.get(key, default)!r`: it returns repr() of
// value, falling back to the repr of default when value is absent (nil).
func ifThenRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	return ifThenPyRepr(value)
}

// ifThenPyRepr mirrors Python repr(v) for the scalar types a YAML load produces,
// used to build the validation error strings.
func ifThenPyRepr(v any) string {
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
	workflows.RegisterStep(ifThenTypeKey, func() workflows.StepBase {
		return &IfThenStep{}
	})
}
