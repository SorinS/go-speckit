// This file is a faithful Go port of
// src/specify_cli/workflows/steps/switch/__init__.py from the Python spec-kit
// CLI: the "switch" step, a multi-branch dispatch on an expression.
package steps

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// switchTypeKey is the type: value the switch step declares in workflow YAML.
// Mirrors Python SwitchStep.type_key.
const switchTypeKey = "switch"

// SwitchStep is a multi-branch dispatch on an expression.
//
// It evaluates expression: once, matches the (string-coerced) result against
// the cases: keys (exact, string-coerced match), and falls through to
// default: when no case matches. Ported from Python SwitchStep.
type SwitchStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("switch"). Mirrors SwitchStep.type_key.
func (SwitchStep) TypeKey() string {
	return switchTypeKey
}

// Execute evaluates the expression, string-coerces the result, and returns the
// matched case's nested steps (or the default steps) for the engine to run.
// Mirrors Python SwitchStep.execute.
func (SwitchStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	expression, ok := config["expression"]
	if !ok {
		expression = ""
	}
	value, err := expressions.EvaluateExpression(expression, ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	// String-coerce for matching (str(value) if value is not None else "").
	strValue := ""
	if value != nil {
		strValue = switchPyStr(value)
	}

	cases := switchCases(config["cases"])
	for _, c := range cases {
		if switchPyStr(c.key) == strValue {
			return workflows.StepResult{
				Status: workflows.StepStatusCompleted,
				Output: map[string]any{
					"matched_case":     switchPyStr(c.key),
					"expression_value": value,
				},
				NextSteps: switchToStepList(c.val),
			}, nil
		}
	}

	// Default fallback.
	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: map[string]any{
			"matched_case":     "__default__",
			"expression_value": value,
		},
		NextSteps: switchToStepList(config["default"]),
	}, nil
}

// Validate checks the switch configuration: the base "id" field plus a required
// "expression", a mapping "cases" whose values are lists, and an optional list
// "default". Ports SwitchStep.validate.
func (s SwitchStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	idRepr := switchRepr(config["id"], "?")

	if _, ok := config["expression"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"Switch step %s is missing 'expression' field.", idRepr))
	}

	casesRaw, hasCases := config["cases"]
	if hasCases && !switchIsMapping(casesRaw) {
		errors = append(errors, fmt.Sprintf(
			"Switch step %s: 'cases' must be a mapping.", idRepr))
	} else {
		for _, c := range switchCases(casesRaw) {
			if _, isList := c.val.([]any); !isList {
				errors = append(errors, fmt.Sprintf(
					"Switch step %s: case %s must be a list of steps.",
					idRepr, switchPyRepr(c.key)))
			}
		}
	}

	if def, ok := config["default"]; ok && def != nil {
		if _, isList := def.([]any); !isList {
			errors = append(errors, fmt.Sprintf(
				"Switch step %s: 'default' must be a list of steps.", idRepr))
		}
	}
	return errors
}

// switchCase pairs a case key with its list of nested steps.
type switchCase struct {
	key any
	val any
}

// switchCases returns the cases: mapping as an ordered-agnostic slice of
// key/value pairs. A missing or non-mapping value yields no cases, mirroring
// Python's config.get("cases", {}) followed by isinstance checks. Both YAML
// mapping representations (map[string]any and map[any]any) are handled.
func switchCases(v any) []switchCase {
	switch m := v.(type) {
	case map[string]any:
		out := make([]switchCase, 0, len(m))
		for k, val := range m {
			out = append(out, switchCase{key: k, val: val})
		}
		return out
	case map[any]any:
		out := make([]switchCase, 0, len(m))
		for k, val := range m {
			out = append(out, switchCase{key: k, val: val})
		}
		return out
	default:
		return nil
	}
}

// switchIsMapping reports whether v is a YAML mapping (Python isinstance(v,
// dict)).
func switchIsMapping(v any) bool {
	switch v.(type) {
	case map[string]any, map[any]any:
		return true
	default:
		return false
	}
}

// switchToStepList converts a case's step list into the engine's []map[string]any
// representation, skipping any non-mapping elements. A non-list value yields an
// empty list, matching Python's default of an empty next_steps.
func switchToStepList(v any) []map[string]any {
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

// switchPyStr mirrors Python str(v) for the scalar and container values an
// expression evaluation or a YAML mapping key can produce, so case matching and
// the matched_case output coerce values the way the Python step does.
func switchPyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return switchPyFloat(t)
	case float32:
		return switchPyFloat(float64(t))
	default:
		return fmt.Sprintf("%v", t)
	}
}

// switchPyFloat renders a float the way Python str(float) does for the common
// case, ensuring an integral value keeps its trailing ".0" (Python: str(1.0)
// == "1.0").
func switchPyFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		s += ".0"
	}
	return s
}

// switchRepr mirrors Python's `config.get(key, default)!r`: it returns repr() of
// value, falling back to the repr of default when value is absent (nil).
func switchRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	return switchPyRepr(value)
}

// switchPyRepr mirrors Python repr(v) for the scalar types a YAML load or an
// expression evaluation produces, used to build the validation error strings.
func switchPyRepr(v any) string {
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
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return switchPyFloat(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func init() {
	workflows.RegisterStep(switchTypeKey, func() workflows.StepBase {
		return &SwitchStep{}
	})
}
