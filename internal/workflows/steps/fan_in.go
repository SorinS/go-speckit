// Package steps holds the built-in workflow step implementations. Each step
// self-registers with the workflows step registry from its init() function.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/fan_in/__init__.py from the Python spec-kit
// CLI: the "fan-in" step, a join point that aggregates the outputs of the
// parallel steps named in its wait_for: list.
package steps

import (
	"fmt"
	"strings"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// fanInTypeKey is the type: value the fan-in step declares in workflow YAML.
// Mirrors Python FanInStep.type_key.
const fanInTypeKey = "fan-in"

// FanInStep is a join point that aggregates results from wait_for: steps.
//
// It reads the completed step outputs from ctx.Steps and collects them into
// output.results. It does not block; it relies on the engine having executed
// the referenced steps first. Ported from Python FanInStep.
type FanInStep struct {
	workflows.BaseStep
}

// TypeKey returns the step's type key ("fan-in"). Mirrors FanInStep.type_key.
func (FanInStep) TypeKey() string {
	return fanInTypeKey
}

// Execute collects the outputs of the wait_for: steps into results, then
// resolves any output: expressions with ctx.FanIn temporarily set to
// {"results": results} (restored afterwards, even on error). Ported from the
// Python execute().
func (FanInStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	waitFor, _ := config["wait_for"].([]any)

	outputConfig, ok := config["output"].(map[string]any)
	if !ok {
		// Mirrors `config.get("output") or {}` followed by the isinstance
		// guard: a missing, nil, or non-dict output is treated as empty.
		outputConfig = map[string]any{}
	}

	// Collect results from referenced steps.
	results := []any{}
	for _, sid := range waitFor {
		stepID, _ := sid.(string)
		stepData := ctx.Steps[stepID] // nil map reads as empty, ~ dict default
		output, has := stepData["output"]
		if !has {
			output = map[string]any{}
		}
		results = append(results, output)
	}

	// Resolve output expressions with fan_in in context.
	prevFanIn := ctx.FanIn
	ctx.FanIn = map[string]any{"results": results}
	// Restore previous fan_in state even if evaluation fails.
	defer func() { ctx.FanIn = prevFanIn }()

	resolvedOutput := map[string]any{"results": results}
	for key, expr := range outputConfig {
		if s, isStr := expr.(string); isStr && strings.Contains(s, "{{") {
			val, err := expressions.EvaluateExpression(expr, ctx)
			if err != nil {
				return workflows.StepResult{}, err
			}
			resolvedOutput[key] = val
		} else {
			resolvedOutput[key] = expr
		}
	}

	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: resolvedOutput,
	}, nil
}

// Validate checks the fan-in configuration: it requires the base "id" field
// plus a non-empty list "wait_for" of step IDs. Ports FanInStep.validate.
func (s FanInStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	waitFor, isList := config["wait_for"].([]any)
	if !isList || len(waitFor) == 0 {
		errors = append(errors, fmt.Sprintf(
			"Fan-in step %s: 'wait_for' must be a non-empty list of step IDs.",
			fanInRepr(config["id"], "?"),
		))
	}
	return errors
}

// fanInRepr mirrors Python's `config.get("id", "?")!r`: it returns repr() of
// the value, falling back to the repr of the given default when absent (nil).
func fanInRepr(value any, def string) string {
	if value == nil {
		return "'" + def + "'"
	}
	if s, ok := value.(string); ok {
		return "'" + s + "'"
	}
	return fmt.Sprintf("%v", value)
}

func init() {
	workflows.RegisterStep(fanInTypeKey, func() workflows.StepBase {
		return &FanInStep{}
	})
}
