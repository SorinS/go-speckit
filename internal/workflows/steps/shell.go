// Shell step — run a local shell command.
//
// Faithful Go port of
// src/specify_cli/workflows/steps/shell/__init__.py from the Python spec-kit
// CLI. It implements the "shell" step kind: it runs a local (non-agent) shell
// command via the system shell, capturing exit code and stdout/stderr, and
// optionally parsing stdout as JSON when output_format: json is declared.
package steps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
)

// shellTimeout is the wall-clock limit for a shell command, matching the
// Python subprocess.run(..., timeout=300).
const shellTimeout = 300 * time.Second

func init() {
	workflows.RegisterStep("shell", func() workflows.StepBase { return &ShellStep{} })
}

// ShellStep runs a local shell command (non-agent), capturing exit code and
// stdout/stderr. Ported from the Python ShellStep class (type_key = "shell").
type ShellStep struct {
	workflows.BaseStep
}

// TypeKey matches the type: value in workflow YAML. Mirrors Python's
// ShellStep.type_key = "shell".
func (*ShellStep) TypeKey() string { return "shell" }

// Execute runs the configured shell command. It ports ShellStep.execute:
//
//   - resolves the "run" field (evaluating {{ ... }} expressions),
//   - runs it through the system shell with a 300s timeout in project_root,
//   - captures exit_code/stdout/stderr into output,
//   - fails the step on a non-zero exit,
//   - optionally parses stdout as JSON under output.data when
//     output_format: json is declared (a parse failure fails the step),
//   - maps a timeout and a start/OS failure to the two dedicated failure
//     branches.
func (*ShellStep) Execute(config map[string]any, ctx *workflows.StepContext) (workflows.StepResult, error) {
	// run_cmd = config.get("run", "")
	var runCmdRaw any = ""
	if v, ok := config["run"]; ok {
		runCmdRaw = v
	}
	// if isinstance(run_cmd, str) and "{{" in run_cmd:
	//     run_cmd = evaluate_expression(run_cmd, context)
	if s, ok := runCmdRaw.(string); ok && strings.Contains(s, "{{") {
		evaluated, err := expressions.EvaluateExpression(s, ctx)
		if err != nil {
			// A raised evaluate_expression error propagates (Python raise).
			return workflows.StepResult{}, err
		}
		runCmdRaw = evaluated
	}
	// run_cmd = str(run_cmd)
	runCmd := shellPyStr(runCmdRaw)

	// cwd = context.project_root or "."
	cwd := ctx.ProjectRoot
	if cwd == "" {
		cwd = "."
	}

	// NOTE: the shell is required to support pipes, redirects, and
	// multi-command expressions in workflow YAML. Workflow authors control
	// commands; catalog-installed workflows should be reviewed before use
	// (see PUBLISHING.md for security guidance).
	runCtx, cancel := context.WithTimeout(context.Background(), shellTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", runCmd)
	cmd.Dir = cwd
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()

	// Timeout branch — mirrors subprocess.TimeoutExpired.
	if runCtx.Err() == context.DeadlineExceeded {
		return workflows.StepResult{
			Status: workflows.StepStatusFailed,
			Error:  "Shell command timed out after 300 seconds.",
			Output: map[string]any{"exit_code": -1, "stdout": "", "stderr": "timeout"},
		}, nil
	}

	// OSError branch — the command could not be started (e.g. shell missing).
	// A non-zero exit yields *exec.ExitError, which is handled via the normal
	// (non-error) path below and must NOT be treated as an OSError.
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return workflows.StepResult{
			Status: workflows.StepStatusFailed,
			Error:  fmt.Sprintf("Shell command failed: %s", runErr),
			Output: map[string]any{"exit_code": -1, "stdout": "", "stderr": runErr.Error()},
		}, nil
	}

	// returncode: 0 on success, else the process exit code.
	returnCode := 0
	if exitErr != nil {
		returnCode = exitErr.ExitCode()
	}

	stdoutStr := stdout.String()
	output := map[string]any{
		"exit_code": returnCode,
		"stdout":    stdoutStr,
		"stderr":    stderr.String(),
	}

	if returnCode != 0 {
		return workflows.StepResult{
			Status: workflows.StepStatusFailed,
			Error:  fmt.Sprintf("Shell command exited with code %d.", returnCode),
			Output: output,
		}, nil
	}

	if config["output_format"] == "json" {
		// Opt-in structured output: expose the parsed stdout under
		// output.data so later steps can consume typed values (e.g. a
		// fan-out's items:). A parse failure fails the step — declaring
		// output_format: json is a contract.
		var data any
		if err := json.Unmarshal([]byte(stdoutStr), &data); err != nil {
			return workflows.StepResult{
				Status: workflows.StepStatusFailed,
				Error: fmt.Sprintf(
					"Shell step %s declared output_format: json but stdout is not valid JSON: %s",
					shellIDRepr(config), err,
				),
				Output: output,
			}, nil
		}
		output["data"] = data
	}

	return workflows.StepResult{
		Status: workflows.StepStatusCompleted,
		Output: output,
	}, nil
}

// Validate checks the shell step configuration. It ports ShellStep.validate:
// after the base checks it requires a "run" field and constrains
// output_format to "json" when present.
func (s *ShellStep) Validate(config map[string]any) []string {
	errs := s.BaseStep.Validate(config)
	if _, ok := config["run"]; !ok {
		errs = append(errs, fmt.Sprintf("Shell step %s is missing 'run' field.", shellIDRepr(config)))
	}
	if of, ok := config["output_format"]; ok && of != nil {
		if of != "json" {
			errs = append(errs, fmt.Sprintf(
				"Shell step %s: 'output_format' must be 'json' when present, got %s.",
				shellIDRepr(config), shellPyRepr(of),
			))
		}
	}
	return errs
}

// shellIDRepr renders config['id'] the way Python's f"{config.get('id', '?')!r}"
// does: the id (defaulting to '?') formatted with repr().
func shellIDRepr(config map[string]any) string {
	if id, ok := config["id"]; ok {
		return shellPyRepr(id)
	}
	return shellPyRepr("?")
}

// shellPyRepr approximates Python's repr() for the value types that appear in
// step config: strings are wrapped in single quotes (with escaping), None/bool
// use Python spelling, everything else falls back to %v.
func shellPyRepr(v any) string {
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

// shellPyStr approximates Python's str() for the value types that can result
// from resolving the "run" field: None/bool use Python spelling, strings pass
// through, everything else falls back to %v.
func shellPyStr(v any) string {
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
