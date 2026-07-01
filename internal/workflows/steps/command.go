// Package steps holds the built-in workflow step types. Each step type embeds
// workflows.BaseStep, implements the workflows.StepBase contract, and
// self-registers with the engine via workflows.RegisterStep from an init()
// function. The package imports workflows (never the reverse).
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/command/__init__.py from the Python spec-kit
// CLI — the default "command" step, which dispatches a Spec Kit command to an
// integration CLI.
package steps

import (
	"fmt"
	"strconv"
	"strings"

	"os/exec"

	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// commandTypeKey is the type: value this step matches in workflow YAML (Python
// CommandStep.type_key).
const commandTypeKey = "command"

func init() {
	workflows.RegisterStep(commandTypeKey, func() workflows.StepBase {
		return &CommandStep{}
	})
}

// CommandStep is the default step type — it invokes a Spec Kit command via the
// integration CLI.
//
// The command files (skills, markdown, TOML) are already installed in the
// integration's directory on disk. This step tells the CLI to execute the
// command by name (e.g. "/speckit.specify" or "/speckit-specify") rather than
// reading the file contents.
//
// CLI output is streamed to the terminal for live progress. output.exit_code
// is always captured and can be referenced by later steps (e.g.
// {{ steps.specify.output.exit_code }}). Full stdout/stderr capture is a
// planned enhancement.
//
// Ported from Python CommandStep(StepBase).
type CommandStep struct {
	workflows.BaseStep
}

// TypeKey ports CommandStep.type_key.
func (*CommandStep) TypeKey() string { return commandTypeKey }

// Execute ports CommandStep.execute.
func (*CommandStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	// command = config.get("command", "")
	var command any = ""
	if v, ok := config["command"]; ok {
		command = v
	}

	// input_data = config.get("input", {})
	inputData, _ := config["input"].(map[string]any)

	// Resolve expressions in input.
	resolvedInput := map[string]any{}
	for key, value := range inputData {
		resolved, err := expressions.EvaluateExpression(value, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		resolvedInput[key] = resolved
	}

	// Resolve integration (step → workflow default → project default).
	var integration any
	if v, ok := config["integration"]; ok {
		integration = v
	}
	if !commandTruthy(integration) {
		integration = ctx.DefaultIntegration
	}
	if s, ok := integration.(string); ok && s != "" && strings.Contains(s, "{{") {
		resolved, err := expressions.EvaluateExpression(s, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		integration = resolved
	}

	// Resolve model.
	var model any
	if v, ok := config["model"]; ok {
		model = v
	}
	if !commandTruthy(model) {
		model = ctx.DefaultModel
	}
	if s, ok := model.(string); ok && s != "" && strings.Contains(s, "{{") {
		resolved, err := expressions.EvaluateExpression(s, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
		model = resolved
	}

	// Merge options (workflow defaults ← step overrides).
	options := map[string]any{}
	for k, v := range ctx.DefaultOptions {
		options[k] = v
	}
	if stepOptions, ok := config["options"].(map[string]any); ok && len(stepOptions) > 0 {
		for k, v := range stepOptions {
			options[k] = v
		}
	}

	// Attempt CLI dispatch.
	argsStr := ""
	if v, ok := resolvedInput["args"]; ok {
		argsStr = commandPyStr(v)
	}
	commandStr, _ := command.(string)
	dispatchResult := commandTryDispatch(commandStr, integration, model, argsStr, ctx)

	output := map[string]any{
		"command":     command,
		"integration": integration,
		"model":       model,
		"options":     options,
		"input":       resolvedInput,
	}

	res := workflows.NewStepResult()
	res.Output = output

	if dispatchResult != nil {
		output["exit_code"] = dispatchResult.ExitCode
		output["stdout"] = dispatchResult.Stdout
		output["stderr"] = dispatchResult.Stderr
		output["dispatched"] = true
		if dispatchResult.ExitCode != 0 {
			errMsg := dispatchResult.Stderr
			if errMsg == "" {
				errMsg = fmt.Sprintf("Command exited with code %d", dispatchResult.ExitCode)
			}
			res.Status = workflows.StepStatusFailed
			res.Error = errMsg
			return res, nil
		}
		res.Status = workflows.StepStatusCompleted
		return res, nil
	}

	output["exit_code"] = 1
	output["dispatched"] = false
	res.Status = workflows.StepStatusFailed
	res.Error = fmt.Sprintf(
		"Cannot dispatch command %s: integration %s CLI not found or not installed. "+
			"Install the CLI tool or check 'specify integration list'.",
		commandPyRepr(command), commandPyRepr(integration),
	)
	return res, nil
}

// commandDispatcher is the subset of the integration contract this step needs to
// invoke a command through the CLI. integrations.Integration does not expose
// DispatchCommand, so the step type-asserts the concrete integration (which
// embeds *integrations.Base, or overrides DispatchCommand as CopilotIntegration
// does) to this interface. Mirrors Python calling impl.dispatch_command.
type commandDispatcher interface {
	DispatchCommand(self integrations.Integration, commandName, args string, opts integrations.DispatchOpts) (integrations.DispatchResult, error)
}

// Compile-time guarantees that both the promoted *integrations.Base method (via
// a format base) and the CopilotIntegration override satisfy commandDispatcher,
// so the runtime type assertion in commandTryDispatch cannot silently miss
// dispatch for a well-formed integration.
var (
	_ commandDispatcher = (*integrations.MarkdownIntegration)(nil)
	_ commandDispatcher = (*integrations.CopilotIntegration)(nil)
)

// commandTryDispatch ports CommandStep._try_dispatch: invoke command by name
// through the integration CLI. Returns the dispatch result, or nil if dispatch
// is not possible (integration not found, CLI not installed, or dispatch not
// supported).
func commandTryDispatch(command string, integration, model any, args string, ctx *workflows.StepContext) *integrations.DispatchResult {
	// if not integration_key: return None
	integrationKey, ok := integration.(string)
	if !ok || integrationKey == "" {
		return nil
	}

	// impl = get_integration(integration_key)
	impl := integrations.For(integrationKey)
	if impl == nil {
		return nil
	}

	// Build sample args for fallback executable detection when impl.key is not
	// executable. exec_args = impl.build_exec_args("test")
	execArgs := impl.BuildExecArgs("test", "", true)

	// Check if the CLI tool is actually installed. Try the integration key first
	// (covers most agents), then fall back to exec_args[0] for agents whose
	// executable differs.
	cliPath := commandWhich(impl.Key())
	fallbackPath := ""
	if len(execArgs) > 0 {
		fallbackPath = commandWhich(execArgs[0])
	}
	if cliPath == "" && fallbackPath == "" {
		return nil
	}

	dispatcher, ok := impl.(commandDispatcher)
	if !ok {
		return nil
	}

	// project_root = Path(context.project_root) if context.project_root else None
	opts := integrations.DispatchOpts{
		ProjectRoot: ctx.ProjectRoot,
		Stream:      true, // dispatch_command default stream=True
	}
	if s, ok := model.(string); ok {
		opts.Model = s
	}

	// try: impl.dispatch_command(...) except (NotImplementedError, OSError): None
	result, err := dispatcher.DispatchCommand(impl, command, args, opts)
	if err != nil {
		return nil
	}
	return &result
}

// Validate ports CommandStep.validate.
func (s *CommandStep) Validate(config map[string]any) []string {
	errors := s.BaseStep.Validate(config)
	if _, ok := config["command"]; !ok {
		var id any = "?"
		if v, ok := config["id"]; ok {
			id = v
		}
		errors = append(errors,
			fmt.Sprintf("Command step %s is missing 'command' field.", commandPyRepr(id)))
	}
	return errors
}

// commandWhich mirrors shutil.which: returns the resolved path for name, or ""
// when name is empty or the executable is not found on PATH.
func commandWhich(name string) string {
	if name == "" {
		return ""
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

// commandTruthy mirrors Python truthiness for YAML/config-loaded values, used
// for the `config.get(...) or default` fallbacks.
func commandTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case []any:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	default:
		return true
	}
}

// commandPyStr mirrors Python str(v) for the values this step stringifies
// (str(resolved_input.get("args", ""))).
func commandPyStr(v any) string {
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
		return commandFloatStr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// commandPyRepr mirrors Python repr(v) for the values interpolated into this
// step's error messages via the {!r} conversion.
func commandPyRepr(v any) string {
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
		return commandFloatStr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// commandFloatStr mirrors Python's repr/str of a float: integral values keep a
// trailing ".0" (e.g. 1.0 → "1.0").
func commandFloatStr(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") { // no decimal point, exponent, or inf/nan
		s += ".0"
	}
	return s
}
