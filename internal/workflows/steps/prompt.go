// Prompt step — sends an arbitrary prompt to an integration CLI.
//
// Faithful Go port of
// src/specify_cli/workflows/steps/prompt/__init__.py from the Python spec-kit
// CLI. It implements the "prompt" step kind: unlike the "command" step (which
// invokes an installed Spec Kit command by name), the prompt step sends an
// arbitrary inline prompt: string directly to the integration CLI. CLI output
// is streamed to the terminal for live progress; output.exit_code is always
// captured so later steps can reference it.
package steps

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

func init() {
	workflows.RegisterStep("prompt", func() workflows.StepBase { return &PromptStep{} })
}

// PromptStep sends a free-form prompt to an integration CLI. Ported from the
// Python PromptStep class (type_key = "prompt").
type PromptStep struct {
	workflows.BaseStep
}

// TypeKey matches the type: value in workflow YAML. Mirrors Python's
// PromptStep.type_key = "prompt".
func (*PromptStep) TypeKey() string { return "prompt" }

// promptDispatchResult mirrors the dict returned by Python's _try_dispatch:
// the exit code plus the (currently always empty) captured stdout/stderr. A
// nil *promptDispatchResult stands in for Python's `return None` (prompt could
// not be dispatched).
type promptDispatchResult struct {
	exitCode int
	stdout   string
	stderr   string
}

// Execute runs the prompt step. It ports PromptStep.execute:
//
//   - resolves the "prompt" field (always evaluating {{ ... }} expressions) and
//     coerces the result to a string,
//   - resolves the integration and model (step config → workflow default),
//     evaluating them when they are template strings,
//   - attempts to dispatch the prompt through the integration CLI,
//   - on a successful dispatch, records exit_code/stdout/stderr/dispatched and
//     fails the step on a non-zero exit,
//   - when no dispatch is possible, records exit_code=1/dispatched=false and
//     fails the step with a "cannot dispatch" error.
func (*PromptStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	// prompt = evaluate_expression(config.get("prompt", ""), context)
	var promptTemplate any = ""
	if v, ok := config["prompt"]; ok {
		promptTemplate = v
	}
	promptVal, err := expressions.EvaluateExpression(promptTemplate, ctx)
	if err != nil {
		// A raised evaluate_expression error propagates (Python raise).
		return workflows.StepResult{}, err
	}
	// if not isinstance(prompt, str): prompt = str(prompt)
	prompt, ok := promptVal.(string)
	if !ok {
		prompt = promptPyStr(promptVal)
	}

	// Resolve integration (step → workflow default).
	// integration = config.get("integration") or context.default_integration
	var integration any = ctx.DefaultIntegration
	if v, ok := config["integration"]; ok && promptTruthy(v) {
		integration = v
	}
	// if integration and isinstance(integration, str) and "{{" in integration:
	if s, ok := integration.(string); ok && s != "" && strings.Contains(s, "{{") {
		ev, err := expressions.EvaluateExpression(s, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		integration = ev
	}

	// Resolve model (step → workflow default).
	// model = config.get("model") or context.default_model
	var model any = ctx.DefaultModel
	if v, ok := config["model"]; ok && promptTruthy(v) {
		model = v
	}
	// if model and isinstance(model, str) and "{{" in model:
	if s, ok := model.(string); ok && s != "" && strings.Contains(s, "{{") {
		ev, err := expressions.EvaluateExpression(s, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		model = ev
	}

	// Attempt CLI dispatch.
	dispatch := promptTryDispatch(prompt, integration, model, ctx)

	output := map[string]any{
		"prompt":      prompt,
		"integration": integration,
		"model":       model,
	}

	if dispatch != nil {
		output["exit_code"] = dispatch.exitCode
		output["stdout"] = dispatch.stdout
		output["stderr"] = dispatch.stderr
		output["dispatched"] = true
		if dispatch.exitCode != 0 {
			errMsg := dispatch.stderr
			if errMsg == "" {
				errMsg = fmt.Sprintf("Prompt exited with code %d", dispatch.exitCode)
			}
			return workflows.StepResult{
				Status: workflows.StepStatusFailed,
				Output: output,
				Error:  errMsg,
			}, nil
		}
		return workflows.StepResult{
			Status: workflows.StepStatusCompleted,
			Output: output,
		}, nil
	}

	output["exit_code"] = 1
	output["dispatched"] = false
	return workflows.StepResult{
		Status: workflows.StepStatusFailed,
		Output: output,
		Error: fmt.Sprintf(
			"Cannot dispatch prompt: integration %s CLI not found or not installed.",
			promptPyRepr(integration),
		),
	}, nil
}

// promptTryDispatch dispatches prompt directly through the integration CLI.
// It ports PromptStep._try_dispatch: it returns nil (Python None) when there is
// no integration/prompt, the integration is unknown, the CLI is not installed,
// exec_args is empty, or the process fails to start (OSError). Output is
// streamed to the terminal; only the exit code is captured.
func promptTryDispatch(prompt string, integration, model any, ctx *workflows.StepContext) *promptDispatchResult {
	// if not integration_key or not prompt: return None
	integrationKey, ok := integration.(string)
	if !ok || integrationKey == "" || prompt == "" {
		return nil
	}

	// impl = get_integration(integration_key); if impl is None: return None
	impl := integrations.For(integrationKey)
	if impl == nil {
		return nil
	}

	// build_exec_args(prompt, model=model, output_json=False)
	var modelStr string
	switch m := model.(type) {
	case nil:
		modelStr = ""
	case string:
		modelStr = m
	default:
		modelStr = promptPyStr(m)
	}
	execArgs := impl.BuildExecArgs(prompt, modelStr, false)

	// Check if the CLI tool is actually installed. Try the integration key
	// first (covers most agents), then fall back to exec_args[0].
	cliFound := false
	if _, err := exec.LookPath(impl.Key()); err == nil {
		cliFound = true
	}
	if !cliFound && len(execArgs) > 0 {
		if _, err := exec.LookPath(execArgs[0]); err == nil {
			cliFound = true
		}
	}
	if !cliFound {
		return nil
	}

	// Prompt dispatch executes exec_args directly; require a non-empty argv.
	if len(execArgs) == 0 {
		return nil
	}

	// project_root = Path(context.project_root) if context.project_root else Path.cwd()
	projectRoot := ctx.ProjectRoot
	if projectRoot == "" {
		if wd, err := os.Getwd(); err == nil {
			projectRoot = wd
		}
	}

	cmd := exec.Command(execArgs[0], execArgs[1:]...)
	cmd.Dir = projectRoot
	// Stream to the terminal for live progress (subprocess.run(text=True) with
	// inherited stdio).
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	runErr := cmd.Run()
	if runErr == nil {
		return &promptDispatchResult{exitCode: 0, stdout: "", stderr: ""}
	}

	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		// KeyboardInterrupt → exit_code 130 with "Interrupted by user".
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			if ws.Signal() == syscall.SIGINT {
				return &promptDispatchResult{exitCode: 130, stdout: "", stderr: "Interrupted by user"}
			}
			// Mirror Python subprocess's -signum convention for other signals.
			return &promptDispatchResult{exitCode: -int(ws.Signal()), stdout: "", stderr: ""}
		}
		return &promptDispatchResult{exitCode: exitErr.ExitCode(), stdout: "", stderr: ""}
	}

	// OSError — the process could not be started.
	return nil
}

// Validate checks the prompt step configuration. It ports PromptStep.validate:
// after the base checks it requires a "prompt" field.
func (s *PromptStep) Validate(config map[string]any) []string {
	errs := s.BaseStep.Validate(config)
	if _, ok := config["prompt"]; !ok {
		errs = append(errs, fmt.Sprintf("Prompt step %s is missing 'prompt' field.", promptIDRepr(config)))
	}
	return errs
}

// promptIDRepr renders config['id'] the way Python's f"{config.get('id', '?')!r}"
// does: the id (defaulting to '?') formatted with repr().
func promptIDRepr(config map[string]any) string {
	if id, ok := config["id"]; ok {
		return promptPyRepr(id)
	}
	return promptPyRepr("?")
}

// promptPyRepr approximates Python's repr() for the value types that appear in
// step config: strings are wrapped in single quotes (with escaping), None/bool
// use Python spelling, everything else falls back to %v.
func promptPyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(x) + "'"
	case bool:
		if x {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", x)
	}
}

// promptPyStr approximates Python's str() for the value types that can result
// from resolving a template field: None/bool use Python spelling, strings pass
// through, everything else falls back to %v.
func promptPyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", x)
	}
}

// promptTruthy mirrors Python's truthiness as used by the `config.get(...) or
// default` fallbacks: nil/false/empty-string/zero are falsy.
func promptTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		return true
	}
}
