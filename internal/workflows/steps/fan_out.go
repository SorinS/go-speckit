// Package steps holds the built-in workflow step implementations. Each step
// self-registers with the workflows step registry from its init() function.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/fan_out/__init__.py from the Python spec-kit
// CLI: the "fan-out" step, which dispatches a step template over a collection.
package steps

import (
	"fmt"
	"strconv"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// fanOutTypeKey is the type: value the fan-out step declares in workflow YAML.
// Mirrors Python FanOutStep.type_key.
const fanOutTypeKey = "fan-out"

// FanOutStep dispatches a step template for each item in a collection.
//
// The engine executes the nested step: template once per item, setting
// context.Item for each iteration. Execution is currently sequential;
// max_concurrency is accepted but not enforced. Ported from Python FanOutStep.
type FanOutStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("fan-out"). Mirrors FanOutStep.type_key.
func (FanOutStep) TypeKey() string {
	return fanOutTypeKey
}

// Execute evaluates the items expression and returns the resolved collection,
// the (unenforced) concurrency limit, and the nested step template for the
// engine to fan out over. A non-list result is treated as a wiring error and
// fails the step, mirroring the Python execute().
func (FanOutStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	itemsExpr, ok := config["items"]
	if !ok {
		itemsExpr = "[]"
	}
	items, err := expressions.EvaluateExpression(itemsExpr, ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	maxConcurrency, ok := config["max_concurrency"]
	if !ok {
		maxConcurrency = 1
	}

	stepTemplate, ok := config["step"]
	if !ok {
		stepTemplate = map[string]any{}
	}

	list, isList := items.([]any)
	if !isList {
		// A non-list here is a wiring error (the expression did not resolve to
		// a collection); silently fanning out over zero items hides it. An
		// explicit empty list remains valid input.
		return workflows.StepResult{
			Status: workflows.StepStatusFailed,
			Error: fmt.Sprintf(
				"Fan-out step %s: 'items' must resolve to a list, got %s from %s.",
				fanOutRepr(config["id"], "?"),
				fanOutPyTypeName(items),
				fanOutRepr(itemsExpr, ""),
			),
			Output: map[string]any{
				"items":           []any{},
				"max_concurrency": maxConcurrency,
				"step_template":   stepTemplate,
				"item_count":      0,
			},
		}, nil
	}

	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: map[string]any{
			"items":           list,
			"max_concurrency": maxConcurrency,
			"step_template":   stepTemplate,
			"item_count":      len(list),
		},
	}, nil
}

// Validate checks the fan-out configuration: it requires the base "id" field
// plus "items" and a mapping "step". Ports FanOutStep.validate.
func (s FanOutStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	if _, ok := config["items"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"Fan-out step %s is missing 'items' field.",
			fanOutRepr(config["id"], "?"),
		))
	}
	if _, ok := config["step"]; !ok {
		errors = append(errors, fmt.Sprintf(
			"Fan-out step %s is missing 'step' field (nested step template).",
			fanOutRepr(config["id"], "?"),
		))
	}
	if step, ok := config["step"]; ok && step != nil {
		if _, isMap := step.(map[string]any); !isMap {
			errors = append(errors, fmt.Sprintf(
				"Fan-out step %s: 'step' must be a mapping.",
				fanOutRepr(config["id"], "?"),
			))
		}
	}
	return errors
}

// fanOutRepr mirrors Python's `config.get(key, default)!r` used in the error
// strings: it returns the repr() of value, falling back to the repr of the
// given default when value is absent (nil).
func fanOutRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	return fanOutPyRepr(value)
}

// fanOutPyRepr mirrors Python repr(v) for the scalar types a YAML load or an
// expression evaluation produces.
func fanOutPyRepr(v any) string {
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
		return strconv.FormatFloat(t, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// fanOutPyTypeName mirrors Python's type(v).__name__ for the values an
// expression can resolve to, so the wiring-error message names the offending
// type the way the Python step does.
func fanOutPyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case int, int64, int32:
		return "int"
	case float64, float32:
		return "float"
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func init() {
	workflows.RegisterStep(fanOutTypeKey, func() workflows.StepBase {
		return &FanOutStep{}
	})
}
