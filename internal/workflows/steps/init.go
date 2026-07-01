// Package steps implements the concrete workflow step types that self-register
// into the workflow engine's step registry (internal/workflows).
//
// This file is a faithful Go port of
// src/specify_cli/workflows/steps/init/__init__.py from the Python spec-kit
// CLI. It provides the "init" step, which bootstraps a Spec Kit project from
// within a workflow — the same scaffolding as `specify init` — by invoking the
// init command in-process and capturing its exit code and output.
//
// Because the CLI layer (internal/cli) is not importable from here without
// creating an import cycle (cli blank-imports this package to trigger step
// registration), the actual in-process `specify init` invocation is dispatched
// through the package-level InitRunner hook, which the CLI wires up. This
// mirrors the OpenURL hook idiom in internal/workflows/catalog.go and is the Go
// analogue of the Python `from specify_cli import app` lazy import inside
// _run_init.
package steps

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// InitRunner is the hook wired by the CLI to invoke `specify init` in-process,
// mirroring the Python `from specify_cli import app; CliRunner().invoke(app,
// argv)`. It returns the exit code, captured stdout, captured stderr, and any
// runtime error (the Go analogue of CliRunner's result.exception). When nil,
// the init step reports that the command is unavailable.
//
// The CLI sets this at startup (a cross-package gap resolved by the wiring
// layer); the steps package deliberately does not depend on internal/cli to
// keep the import direction cli -> steps -> workflows acyclic.
var InitRunner func(argv []string) (exitCode int, stdout string, stderr string, exc error)

// initEngineOwnedDirs are the directories the workflow engine may create before
// steps run. They are excluded from the "non-empty directory" fast-fail check so
// that here: true works without requiring force: true when the only
// pre-existing content is engine run-state. Ports _ENGINE_OWNED_DIRS.
var initEngineOwnedDirs = map[string]struct{}{
	".specify": {},
}

// initValidScriptTypes returns the valid script values, derived from the
// canonical source in the agents package. Ports VALID_SCRIPT_TYPES =
// tuple(SCRIPT_TYPE_CHOICES.keys()).
func initValidScriptTypes() []string {
	out := make([]string, len(agents.ScriptTypeChoices))
	for i, c := range agents.ScriptTypeChoices {
		out[i] = c.Key
	}
	return out
}

// initScriptTypesRepr renders the valid script types the way Python's
// `' or '.join(repr(s) for s in VALID_SCRIPT_TYPES)` does, e.g. "'sh' or 'ps'".
func initScriptTypesRepr() string {
	parts := make([]string, len(agents.ScriptTypeChoices))
	for i, c := range agents.ScriptTypeChoices {
		parts[i] = "'" + c.Key + "'"
	}
	return strings.Join(parts, " or ")
}

func init() {
	workflows.RegisterStep("init", func() workflows.StepBase { return &InitStep{} })
}

// InitStep bootstraps a project, equivalent to running `specify init`.
//
// The step runs the bundled `specify init` command non-interactively,
// scaffolding templates, scripts, shared infrastructure, and the selected
// coding agent integration into the target directory.
//
// Because workflows run unattended, the step defaults to --ignore-agent-tools
// (skip checks for an installed agent CLI) and resolves the integration from the
// step config, falling back to the workflow-level default integration.
//
// Ported from the Python InitStep (type_key = "init").
type InitStep struct {
	workflows.BaseStep
}

// TypeKey matches the type: value in workflow YAML. Ports type_key = "init".
func (s *InitStep) TypeKey() string { return "init" }

// Execute runs the init step. It faithfully ports InitStep.execute.
func (s *InitStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	project, err := initResolve(config["project"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}
	here, err := initResolveBool(config["here"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	integration, err := initResolve(config["integration"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}
	if !initTruthy(integration) {
		integration, err = initResolve(ctx.DefaultIntegration, ctx)
		if err != nil {
			return workflows.StepResult{}, err
		}
	}
	// Apply the same default that specify init uses in non-interactive mode so
	// that output.integration reflects the actual integration used.
	if !initTruthy(integration) {
		integration = agents.DefaultInitIntegration
	}

	integrationOptions, err := initResolve(config["integration_options"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}
	script, err := initResolve(config["script"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}
	preset, err := initResolve(config["preset"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	force, err := initResolveBool(config["force"], ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}
	// Workflows run unattended; skip the agent CLI presence check by default.
	iatVal, ok := config["ignore_agent_tools"]
	if !ok {
		iatVal = true
	}
	ignoreAgentTools, err := initResolveBool(iatVal, ctx)
	if err != nil {
		return workflows.StepResult{}, err
	}

	argv := []string{"init"}
	switch {
	case here:
		argv = append(argv, "--here")
	case initTruthy(project):
		argv = append(argv, initPyStr(project))
	default:
		// No explicit target → initialize the current directory.
		argv = append(argv, ".")
	}

	// Build the full argv (except --force, which may be set implicitly below) so
	// early-return outputs always reflect the complete command.
	if initTruthy(integration) {
		argv = append(argv, "--integration", initPyStr(integration))
	}
	if initTruthy(integrationOptions) {
		argv = append(argv, "--integration-options", initPyStr(integrationOptions))
	}
	if initTruthy(script) {
		argv = append(argv, "--script", initPyStr(script))
	}
	if initTruthy(preset) {
		argv = append(argv, "--preset", initPyStr(preset))
	}
	if ignoreAgentTools {
		argv = append(argv, "--ignore-agent-tools")
	}

	// When the target is the current directory and force is not set, specify
	// init prompts for confirmation if the directory is not empty. Workflows run
	// unattended (no stdin), so the prompt would abort with a confusing error.
	// Fail fast with an actionable message. Exception: if the only pre-existing
	// content is engine-owned (e.g. .specify/workflows/runs/), treat it as
	// implicitly empty and auto-add --force so init can proceed unattended.
	targetsCurrentDir := here || !initTruthy(project) || initPyStr(project) == "."
	if targetsCurrentDir && !force {
		base := ctx.ProjectRoot
		if base == "" {
			base, _ = os.Getwd()
		}
		entries, rderr := os.ReadDir(base)
		if rderr != nil {
			errorMessage := fmt.Sprintf("Cannot inspect target directory %s: %s", initPyRepr(base), rderr)
			return workflows.StepResult{
				Status: workflows.StepStatusFailed,
				Output: initBuildOutput(argv, project, here, integration, integrationOptions,
					script, preset, force, ignoreAgentTools, 1, "", errorMessage),
				Error: errorMessage,
			}, nil
		}
		hasEngineDirs := false
		hasNonEngineContent := false
		for _, entry := range entries {
			if _, isEngine := initEngineOwnedDirs[entry.Name()]; isEngine && entry.IsDir() {
				hasEngineDirs = true
			} else {
				// Non-engine content found — fail fast.
				hasNonEngineContent = true
				break
			}
		}
		if hasNonEngineContent {
			errorMessage := fmt.Sprintf(
				"Target directory %s is not empty. Set 'force: true' to merge into a non-empty directory.",
				initPyRepr(base))
			return workflows.StepResult{
				Status: workflows.StepStatusFailed,
				Output: initBuildOutput(argv, project, here, integration, integrationOptions,
					script, preset, force, ignoreAgentTools, 1, "", errorMessage),
				Error: errorMessage,
			}, nil
		} else if hasEngineDirs {
			// Only engine-owned dirs exist — implicitly force so specify init
			// doesn't prompt about the non-empty directory. (Skip if the
			// directory is completely empty — no force needed.)
			force = true
		}
	}

	if force {
		argv = append(argv, "--force")
	}

	exitCode, stdout, stderr := s.runInit(argv, ctx)

	output := initBuildOutput(argv, project, here, integration, integrationOptions,
		script, preset, force, ignoreAgentTools, exitCode, stdout, stderr)

	if exitCode != 0 {
		errMsg := strings.TrimSpace(stderr)
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdout)
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("specify init exited with code %d.", exitCode)
		}
		return workflows.StepResult{
			Status: workflows.StepStatusFailed,
			Output: output,
			Error:  errMsg,
		}, nil
	}
	return workflows.StepResult{Status: workflows.StepStatusCompleted, Output: output}, nil
}

// Validate ports InitStep.validate: it enforces the base "id" requirement and
// checks the optional script field.
func (s *InitStep) Validate(config map[string]any) []string {
	errs := s.BaseStep.Validate(config)

	idVal, ok := config["id"]
	if !ok {
		idVal = "?"
	}
	idRepr := initPyRepr(idVal)

	script, present := config["script"]
	if present && script != nil {
		if str, isStr := script.(string); !isStr {
			errs = append(errs, fmt.Sprintf(
				"Init step %s: 'script' must be a string (%s).", idRepr, initScriptTypesRepr()))
		} else if !strings.Contains(str, "{{") && !initInSlice(str, initValidScriptTypes()) {
			errs = append(errs, fmt.Sprintf(
				"Init step %s: 'script' must be %s.", idRepr, initScriptTypesRepr()))
		}
	}
	return errs
}

// runInit invokes `specify init` in-process and captures exit code/output.
//
// It runs with the working directory set to ctx.ProjectRoot so that --here and
// relative project paths target the right place. Ports InitStep._run_init.
func (s *InitStep) runInit(argv []string, ctx *workflows.StepContext) (int, string, string) {
	prevCwd, _ := os.Getwd()
	if ctx.ProjectRoot != "" {
		if err := os.Chdir(ctx.ProjectRoot); err != nil {
			return 1, "", fmt.Sprintf("Cannot enter project root: %s", err)
		}
	}

	var (
		exitCode       int
		stdout, stderr string
		exc            error
	)
	func() {
		defer func() {
			if prevCwd != "" {
				// Best-effort cleanup: avoid masking the init command result if
				// restoring the previous working directory fails.
				_ = os.Chdir(prevCwd)
			}
		}()
		if InitRunner == nil {
			exitCode, stdout, stderr = 1, "", "specify init command is not available."
			return
		}
		exitCode, stdout, stderr, exc = InitRunner(argv)
	}()

	if exitCode != 0 && exc != nil {
		detail := fmt.Sprintf("%T: %s", exc, exc)
		if stderr != "" {
			stderr = strings.TrimSpace(stderr + "\n" + detail)
		} else {
			stderr = detail
		}
	}

	return exitCode, stdout, stderr
}

// initBuildOutput assembles the step's output map. Mirrors the output dict
// built in InitStep.execute (and its early-return variants).
func initBuildOutput(argv []string, project any, here bool, integration, integrationOptions,
	script, preset any, force, ignoreAgentTools bool, exitCode int, stdout, stderr string) map[string]any {
	return map[string]any{
		"argv":                argv,
		"project":             project,
		"here":                here,
		"integration":         integration,
		"integration_options": integrationOptions,
		"script":              script,
		"preset":              preset,
		"force":               force,
		"ignore_agent_tools":  ignoreAgentTools,
		"exit_code":           exitCode,
		"stdout":              stdout,
		"stderr":              stderr,
	}
}

// initResolve resolves {{ ... }} expressions in string config values. Ports
// InitStep._resolve. A non-string value, or a string without "{{", is returned
// unchanged.
func initResolve(value any, ctx *workflows.StepContext) (any, error) {
	if s, ok := value.(string); ok && strings.Contains(s, "{{") {
		return expressions.EvaluateExpression(value, ctx)
	}
	return value, nil
}

// initResolveBool coerces a config value (possibly an expression) to a boolean.
// Ports InitStep._resolve_bool.
func initResolveBool(value any, ctx *workflows.StepContext) (bool, error) {
	resolved, err := initResolve(value, ctx)
	if err != nil {
		return false, err
	}
	if s, ok := resolved.(string); ok {
		t := strings.ToLower(strings.TrimSpace(s))
		return t == "true" || t == "1" || t == "yes", nil
	}
	return initTruthy(resolved), nil
}

// initTruthy mirrors Python bool() truthiness for YAML-loaded values.
func initTruthy(v any) bool {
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
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// initPyStr mirrors Python str(v) for the scalar types produced by a YAML load.
func initPyStr(v any) string {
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
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", x)
	}
}

// initPyRepr mirrors Python repr(v) for the scalar types that appear in the
// init step's error/validation messages (strings quoted with single quotes).
func initPyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + x + "'"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", x)
	}
}

func initInSlice(s string, list []string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}
