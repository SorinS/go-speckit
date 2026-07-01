// Workflow command group — the `specify workflow ...` CLI surface.
//
// Faithful Go port of src/specify_cli/workflows/_commands.py and the
// package-level workflow handlers exported from
// src/specify_cli/workflows/__init__.py (the workflow_add / workflow_remove /
// workflow_step_add / workflow_step_remove functions and load_custom_steps).
//
// The Python module builds a Typer group (workflow) with nested groups
// (workflow catalog, workflow step, workflow step catalog). This file mirrors
// that tree with cobra, matching every subcommand, flag, help string, and
// user-visible output line.
//
// IMPORTANT — steps registration / import cycle:
//
// The Python __init__.py registers the eleven built-in step types via
// _register_builtin_steps(), which imports .steps.command, .steps.gate, etc.
// In the Go port those step packages self-register from their init() functions
// (workflows.RegisterStep), so *something* in the final binary's import graph
// must import github.com/sorins/go-speckit/internal/workflows/steps to make
// those init() functions run.
//
// That blank import CANNOT live in this file: package
// internal/workflows/steps imports package internal/workflows, so a
// workflows→steps import would form an import cycle that the Go compiler
// rejects. The `import _ ".../workflows/steps"` therefore belongs in the
// consuming package (internal/cli, which calls NewWorkflowCommand), not here.
// See the wiring note on NewWorkflowCommand below.
package workflows

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Cross-package hooks (gate-resolved)
// ---------------------------------------------------------------------------
//
// The Python install commands fetch over HTTP through
// specify_cli.authentication.http.open_url and resolve GitHub release-asset
// download URLs through specify_cli._github_http. Those layers are not ported
// in this package; the CLI wires the hooks below (mirroring the OpenURL hook
// already defined in catalog.go). When a hook is nil the corresponding fetch
// fails gracefully, surfacing the same "Failed to download / install" error the
// Python code prints on a network failure.

// FetchURL mirrors specify_cli.authentication.http.open_url(url, timeout=30,
// extra_headers=...). It is the authenticated download used by `workflow add`
// (direct URL + catalog install) and `workflow step add`. Unlike the header-less
// OpenURL hook in catalog.go, it carries the optional extra request headers the
// Python code sends (Accept: application/octet-stream for resolved GitHub
// release assets).
var FetchURL func(rawurl string, timeout int, extraHeaders map[string]string) (CatalogResponse, error)

// GitHubProviderHosts mirrors
// specify_cli.authentication.http.github_provider_hosts(): the set of hosts
// treated as GitHub instances for release-asset resolution.
var GitHubProviderHosts func() []string

// ResolveGitHubReleaseAssetURL mirrors
// specify_cli._github_http.resolve_github_release_asset_api_url(url, open_url,
// timeout=30, github_hosts=...): given a GitHub release/download URL it returns
// the API asset URL to fetch instead (with an Accept: application/octet-stream
// header), or "" when the URL is not a resolvable GitHub asset.
var ResolveGitHubReleaseAssetURL func(rawurl string, timeout int, githubHosts []string) string

// ---------------------------------------------------------------------------
// Engine surface (implemented in engine.go — same package)
// ---------------------------------------------------------------------------
//
// This file references the workflow engine ported from
// src/specify_cli/workflows/engine.py. The engine lives in engine.go in this
// same package; the symbols below are the surface these commands rely on. They
// are documented here so a reconciliation gate can align exact names/shapes:
//
//   type WorkflowDefinition struct {
//       ID, Name, Version, Author, Description, DefaultIntegration string
//       Inputs      map[string]any // input name -> definition (dict or scalar)
//       InputsOrder []string       // insertion order of Inputs (Python dict order)
//       Steps       []map[string]any
//   }
//   func WorkflowDefinitionFromYAML(path string) (*WorkflowDefinition, error)
//   func ValidateWorkflow(def *WorkflowDefinition) []string
//
//   type RunState struct {
//       RunID, WorkflowID       string
//       Status                  RunStatus
//       CurrentStepID           string
//       CurrentStepIndex        int
//       CreatedAt, UpdatedAt    string
//       StepResults             map[string]map[string]any
//       StepOrder               []string // insertion order of StepResults
//   }
//   func LoadRunState(runID, projectRoot string) (*RunState, error)
//
//   type WorkflowEngine struct {
//       ProjectRoot string
//       OnStepStart func(stepID, label string)
//   }
//   func NewWorkflowEngine(projectRoot string) *WorkflowEngine
//   func (e *WorkflowEngine) LoadWorkflow(source string) (*WorkflowDefinition, error)
//   func (e *WorkflowEngine) Validate(def *WorkflowDefinition) []string
//   func (e *WorkflowEngine) Execute(def *WorkflowDefinition, inputs map[string]any) (*RunState, error)
//   func (e *WorkflowEngine) Resume(runID string, inputs map[string]any) (*RunState, error)
//   func (e *WorkflowEngine) ListRuns() ([]map[string]any, error)
//
// Error discrimination mirrors the Python except clauses:
//   - FileNotFoundError  -> errors.Is(err, fs.ErrNotExist)
//   - ValueError         -> *WorkflowValueError (errors.As); the engine's
//                           analog of a raised ValueError, carrying Message.

// WorkflowValueError is the engine's analog of a Python ValueError raised by
// LoadWorkflow / Execute / Resume (invalid workflow, bad input coercion, etc.).
// It is defined in engine.go; the declaration is referenced here only through
// errors.As in isValueError. (This comment documents the contract; the type
// itself lives with the engine.)

// isValueError reports whether err is the engine's ValueError analog, letting
// the run/resume handlers distinguish a graceful "Error: <msg>" from an
// unexpected "Workflow failed: <msg>" (Python: except ValueError vs except
// Exception).
func isValueError(err error) bool {
	var ve *WorkflowValueError
	return errors.As(err, &ve)
}

// ---------------------------------------------------------------------------
// Exit handling
// ---------------------------------------------------------------------------

// exitCode carries a process exit status up to main (which dispatches on the
// Code() int method), mirroring typer.Exit(code). A zero code is represented as
// a nil error by exitWith so a successful command exits 0 cleanly.
type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCode) Code() int     { return e.code }

// exit returns a non-nil exit error for code, mirroring `raise typer.Exit(code)`
// where code is always non-zero at the call site.
func exit(code int) error { return exitCode{code: code} }

// exitWith returns nil for code 0 (clean success) and an exitCode error
// otherwise. Used at the tail of run/resume, which always raise typer.Exit.
func exitWith(code int) error {
	if code == 0 {
		return nil
	}
	return exitCode{code: code}
}

// printErr writes a red "Error:" line, the ubiquitous Python
// console.print("[red]Error:[/red] ...") idiom.
func printErr(msg string) { console.Print("[red]Error:[/red] " + msg) }

// ---------------------------------------------------------------------------
// Rich markup escaping
// ---------------------------------------------------------------------------

var richEscapeRe = regexp.MustCompile(`(\\*)(\[[a-z#/@][^\[]*?])`)

// escapeMarkup mirrors rich.markup.escape: it backslash-escapes text that would
// otherwise be interpreted as console markup, preventing markup injection when a
// user-supplied id/repr is interpolated into a styled message. (The Go console
// package's markup handling is simpler than Rich's, so a byte-identical render
// is not possible without editing that package; the injection-prevention intent
// is preserved.)
func escapeMarkup(markup string) string {
	markup = richEscapeRe.ReplaceAllStringFunc(markup, func(m string) string {
		sub := richEscapeRe.FindStringSubmatch(m)
		backslashes, text := sub[1], sub[2]
		return backslashes + backslashes + "\\" + text
	})
	if strings.HasSuffix(markup, "\\") && !strings.HasSuffix(markup, "\\\\") {
		return markup + "\\"
	}
	return markup
}

// ---------------------------------------------------------------------------
// Filesystem helpers
// ---------------------------------------------------------------------------

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func isRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// resolvePath mirrors Path.resolve(): it follows symlinks when the target
// exists, else falls back to an absolute, cleaned path (Python's resolve is
// non-strict and normalizes non-existent paths too).
func resolvePath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

// expandUser expands a leading ~ to the user's home directory, mirroring
// Path(source).expanduser() for the common ~ / ~/... cases.
func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// isLoopbackHost mirrors Python's src_host == "localhost" or
// ip_address(host).is_loopback fallback.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// mapGetStr returns str(m[key]) when present and non-nil, else def — the Python
// m.get(key, def) idiom where def is a string.
func mapGetStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok && v != nil {
		return pyStr(v)
	}
	return def
}

// mapGetBool returns bool(m[key]) when present, else def (m.get(key, def)).
func mapGetBool(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		return pyBool(v)
	}
	return def
}

// ---------------------------------------------------------------------------
// Input parsing
// ---------------------------------------------------------------------------

// parseInputValues parses repeated key=value CLI inputs into a map, exiting with
// an error on any entry missing '='. Mirrors _parse_input_values.
func parseInputValues(inputValues []string) (map[string]any, error) {
	inputs := map[string]any{}
	for _, kv := range inputValues {
		if !strings.Contains(kv, "=") {
			printErr(fmt.Sprintf("Invalid input format: %s (expected key=value)", pyRepr(kv)))
			return nil, exit(1)
		}
		idx := strings.Index(kv, "=")
		key := strings.TrimSpace(kv[:idx])
		value := strings.TrimSpace(kv[idx+1:])
		inputs[key] = value
	}
	return inputs, nil
}

// ---------------------------------------------------------------------------
// Project + storage safety
// ---------------------------------------------------------------------------

// rejectUnsafeDir refuses to proceed when path is a symlink or an existing
// non-directory. Mirrors _reject_unsafe_dir.
func rejectUnsafeDir(path, label string) error {
	if isSymlink(path) {
		printErr("Refusing to use symlinked " + label + " path")
		return exit(1)
	}
	if pathExists(path) && !isDir(path) {
		printErr(label + " path exists but is not a directory")
		return exit(1)
	}
	return nil
}

// rejectUnsafeWorkflowStorage refuses symlinked workflow storage directories.
// Mirrors _reject_unsafe_workflow_storage.
func rejectUnsafeWorkflowStorage(projectRoot string) error {
	if err := rejectUnsafeDir(filepath.Join(projectRoot, ".specify"), ".specify"); err != nil {
		return err
	}
	if err := rejectUnsafeDir(filepath.Join(projectRoot, ".specify", "workflows"), ".specify/workflows"); err != nil {
		return err
	}
	return rejectUnsafeDir(
		filepath.Join(projectRoot, ".specify", "workflows", "runs"),
		".specify/workflows/runs",
	)
}

// requireSpecifyProject returns the current project root if it is a spec-kit
// project (has a .specify/ directory), else prints an error and exits. It then
// rejects symlinked workflow storage. Mirrors specify_cli._require_specify_project
// composed with the _commands.py shim that adds the storage check.
func requireSpecifyProject() (string, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		projectRoot = "."
	}
	if !isDir(filepath.Join(projectRoot, ".specify")) {
		printErr("Not a spec-kit project (no .specify/ directory)")
		console.Print("Run this command from a spec-kit project root")
		return "", exit(1)
	}
	if err := rejectUnsafeWorkflowStorage(projectRoot); err != nil {
		return "", err
	}
	return projectRoot, nil
}

var workflowIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

var reservedWorkflowIDs = map[string]bool{"runs": true, "steps": true}

// validateWorkflowIDOrExit validates that workflowID is a safe installed-workflow
// directory name. Mirrors _validate_workflow_id_or_exit.
func validateWorkflowIDOrExit(workflowID string) error {
	if reservedWorkflowIDs[workflowID] || !workflowIDPattern.MatchString(workflowID) {
		printErr("Invalid workflow ID: " + escapeMarkup(pyRepr(workflowID)))
		return exit(1)
	}
	return nil
}

// safeWorkflowIDDir validates the per-id install directory and returns it.
// Mirrors _safe_workflow_id_dir.
func safeWorkflowIDDir(workflowsDir, workflowID string) (string, error) {
	safeID := escapeMarkup(workflowID)
	if err := validateWorkflowIDOrExit(workflowID); err != nil {
		return "", err
	}

	destDir := filepath.Join(workflowsDir, workflowID)
	if err := rejectUnsafeDir(destDir, ".specify/workflows/"+safeID); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvePath(workflowsDir), resolvePath(destDir))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		printErr("Invalid workflow ID: " + escapeMarkup(pyRepr(workflowID)))
		return "", exit(1)
	}
	workflowYML := filepath.Join(destDir, "workflow.yml")
	if isSymlink(workflowYML) {
		printErr("Refusing to write through symlinked .specify/workflows/" + safeID + "/workflow.yml")
		return "", exit(1)
	}
	if pathExists(workflowYML) && !isRegularFile(workflowYML) {
		printErr(".specify/workflows/" + safeID + "/workflow.yml exists but is not a file")
		return "", exit(1)
	}
	return destDir, nil
}

// ---------------------------------------------------------------------------
// Run/resume machine-readable payloads
// ---------------------------------------------------------------------------

// workflowRunPayload builds the machine-readable summary of a run/resume outcome
// as an insertion-ordered object. Mirrors _workflow_run_payload.
func workflowRunPayload(state *RunState) *orderedObject {
	payload := newOrderedObject()
	payload.Set("run_id", state.RunID)
	payload.Set("workflow_id", state.WorkflowID)
	payload.Set("status", string(state.Status))
	payload.Set("current_step_id", nilIfEmpty(state.CurrentStepID))
	payload.Set("current_step_index", state.CurrentStepIndex)
	if gate := gateOutcome(state); gate != nil {
		payload.Set("gate", gate)
	}
	return payload
}

// nilIfEmpty maps an empty step id to JSON null (Python current_step_id is
// None when unset).
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// isGateStep reports whether a recorded step result is a gate. Mirrors
// _is_gate_step: prefers the persisted "type" field, falling back to the gate's
// unique on_reject output signature only when "type" is absent entirely.
func isGateStep(step map[string]any) bool {
	stepType, hasType := step["type"]
	if hasType {
		if s, ok := stepType.(string); ok && s == "gate" {
			return true
		}
		if pyBool(stepType) {
			return false
		}
	}
	output, ok := step["output"].(map[string]any)
	if !ok {
		return false
	}
	_, has := output["on_reject"]
	return has
}

// gateOutcome returns the gate detail for the structured outcome when the run
// rests at a gate, else nil. Mirrors _gate_outcome.
func gateOutcome(state *RunState) *orderedObject {
	sv := string(state.Status)
	if sv != "paused" && sv != "aborted" {
		return nil
	}
	step, ok := state.StepResults[state.CurrentStepID]
	if !ok || step == nil || !isGateStep(step) {
		return nil
	}
	output, _ := step["output"].(map[string]any)
	if output == nil {
		output = map[string]any{}
	}
	message, hasMessage := output["message"]
	choice, hasChoice := output["choice"]

	out := newOrderedObject()
	out.Set("step_id", nilIfEmpty(state.CurrentStepID))
	if !hasMessage || message == nil {
		out.Set("message", nil)
	} else {
		out.Set("message", pyStr(message))
	}
	out.Set("options", normalizeGateOptions(output["options"]))
	if !hasChoice || choice == nil {
		out.Set("choice", nil)
	} else {
		out.Set("choice", pyStr(choice))
	}
	return out
}

// normalizeGateOptions normalises a gate's options to a stable []string (or nil).
// Mirrors _normalize_gate_options: None stays None; a list maps each element
// through str(); any other scalar becomes a single-element list (a bare string
// is one option, never iterated character-by-character).
func normalizeGateOptions(options any) any {
	if options == nil {
		return nil
	}
	if arr, ok := options.([]any); ok {
		out := make([]any, len(arr))
		for i, o := range arr {
			out[i] = pyStr(o)
		}
		return out
	}
	return []any{pyStr(options)}
}

// runOutcomeExitCode returns the exit code for a finished run/resume: 1 on
// terminal failure (failed/aborted), 0 otherwise. Mirrors _run_outcome_exit_code.
func runOutcomeExitCode(statusValue string) int {
	if statusValue == "failed" || statusValue == "aborted" {
		return 1
	}
	return 0
}

// emitWorkflowJSON writes a workflow payload as machine-readable JSON to stdout,
// bypassing console markup/highlighting. Mirrors _emit_workflow_json
// (print(json.dumps(payload, indent=2))): pyDump with indent 2 reproduces
// json.dumps(indent=2), and the trailing newline matches print().
func emitWorkflowJSON(payload *orderedObject) {
	fmt.Println(string(pyDump(payload, 2)))
}

// withStdoutToStderrWhen runs fn with stdout redirected to stderr while active.
//
// Mirrors _stdout_to_stderr_when. The Python version performs a file-descriptor
// dup2 because step output (the gate step's prompt, and the prompt step's
// subprocess which inherits fd 1) writes to stdout directly, which would corrupt
// a --json stream. In the Go port every such writer resolves the os.Stdout
// package variable at write/exec time — the gate step calls fmt.Println (which
// writes to os.Stdout) and the prompt step sets cmd.Stdout = os.Stdout — so
// swapping the os.Stdout variable to os.Stderr redirects both Go-level writes and
// inherited-subprocess output onto stderr, achieving the same effect as the
// dup2 without an fd-level manipulation. A no-op when active is false.
func withStdoutToStderrWhen(active bool, fn func() error) error {
	if !active {
		return fn()
	}
	saved := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = saved }()
	return fn()
}

// ---------------------------------------------------------------------------
// load_custom_steps
// ---------------------------------------------------------------------------

// LoadCustomSteps mirrors load_custom_steps from the Python __init__.py: it loads
// community-installed custom step types into the step registry and returns the
// type_keys loaded.
//
// The Python implementation dynamically imports .specify/workflows/steps/<id>
// packages via importlib and instantiates their StepBase subclass. Go has no
// runtime import of arbitrary source, so custom step packages installed on disk
// cannot be loaded into a running Go binary. Built-in step types self-register
// through the steps package's init() functions (see the import-cycle note at the
// top of this file), so no dynamic loading is needed for them. This function is
// therefore a no-op that preserves the call site and returns no loaded keys; its
// symlink-refusal preamble is retained as documentation of the original intent.
func LoadCustomSteps(projectRoot string) []string {
	stepsDir := filepath.Join(projectRoot, ".specify", "workflows", "steps")
	current := projectRoot
	for _, part := range []string{".specify", "workflows", "steps"} {
		current = filepath.Join(current, part)
		if isSymlink(current) {
			return nil
		}
	}
	if !isDir(stepsDir) {
		return nil
	}
	return nil
}

// ---------------------------------------------------------------------------
// Status colour maps (Rich style names, keyed by status.value)
// ---------------------------------------------------------------------------

func runStatusColor(status string) string {
	switch status {
	case "completed":
		return "green"
	case "paused":
		return "yellow"
	case "failed", "aborted":
		return "red"
	}
	return "white"
}

// ---------------------------------------------------------------------------
// workflow run
// ---------------------------------------------------------------------------

func workflowRun(source string, inputValues []string, jsonOutput bool) error {
	sourcePath := expandUser(source)
	ext := strings.ToLower(filepath.Ext(sourcePath))
	isFileSource := (ext == ".yml" || ext == ".yaml") && isRegularFile(sourcePath)

	var projectRoot string
	if isFileSource {
		// When running a YAML file directly, use cwd as project root without
		// requiring a .specify/ project directory.
		root, err := os.Getwd()
		if err != nil {
			root = "."
		}
		projectRoot = root
		if err := rejectUnsafeWorkflowStorage(projectRoot); err != nil {
			return err
		}
	} else {
		root, err := requireSpecifyProject()
		if err != nil {
			return err
		}
		projectRoot = root
	}

	LoadCustomSteps(projectRoot)
	engine := NewWorkflowEngine(projectRoot)
	if !jsonOutput {
		engine.OnStepStart = func(sid, label string) {
			console.Print("  ▸ [" + sid + "] " + label + " …")
		}
	}

	loadTarget := source
	if isFileSource {
		loadTarget = sourcePath
	}
	definition, err := engine.LoadWorkflow(loadTarget)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			printErr("Workflow not found: " + source)
			return exit(1)
		}
		if isValueError(err) {
			printErr("Invalid workflow: " + err.Error())
			return exit(1)
		}
		// Unexpected error: propagate (Python leaves it uncaught).
		return err
	}

	// Validate
	if errs := engine.Validate(definition); len(errs) > 0 {
		console.Print("[red]Workflow validation failed:[/red]")
		for _, e := range errs {
			console.Print("  • " + e)
		}
		return exit(1)
	}

	inputs, err := parseInputValues(inputValues)
	if err != nil {
		return err
	}

	if !jsonOutput {
		console.Print(fmt.Sprintf("\n[bold cyan]Running workflow:[/bold cyan] %s (%s)", definition.Name, definition.ID))
		console.Print(fmt.Sprintf("[dim]Version: %s[/dim]\n", definition.Version))
	}

	var state *RunState
	execErr := withStdoutToStderrWhen(jsonOutput, func() error {
		s, e := engine.Execute(definition, inputs)
		state = s
		return e
	})
	if execErr != nil {
		if isValueError(execErr) {
			printErr(execErr.Error())
			return exit(1)
		}
		console.Print("[red]Workflow failed:[/red] " + execErr.Error())
		return exit(1)
	}

	if jsonOutput {
		emitWorkflowJSON(workflowRunPayload(state))
		return exitWith(runOutcomeExitCode(string(state.Status)))
	}

	color := runStatusColor(string(state.Status))
	console.Print(fmt.Sprintf("\n[%s]Status: %s[/%s]", color, string(state.Status), color))
	console.Print("[dim]Run ID: " + state.RunID + "[/dim]")

	if string(state.Status) == "paused" {
		console.Print("\nResume with: [cyan]specify workflow resume " + state.RunID + "[/cyan]")
	}

	return exitWith(runOutcomeExitCode(string(state.Status)))
}

// ---------------------------------------------------------------------------
// workflow resume
// ---------------------------------------------------------------------------

func workflowResume(runID string, inputValues []string, jsonOutput bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	LoadCustomSteps(projectRoot)
	engine := NewWorkflowEngine(projectRoot)
	if !jsonOutput {
		engine.OnStepStart = func(sid, label string) {
			console.Print("  ▸ [" + sid + "] " + label + " …")
		}
	}

	inputs, err := parseInputValues(inputValues)
	if err != nil {
		return err
	}
	// Python passes `inputs or None`: an empty parse result becomes nil.
	if len(inputs) == 0 {
		inputs = nil
	}

	var state *RunState
	resumeErr := withStdoutToStderrWhen(jsonOutput, func() error {
		s, e := engine.Resume(runID, inputs)
		state = s
		return e
	})
	if resumeErr != nil {
		if errors.Is(resumeErr, fs.ErrNotExist) {
			printErr("Run not found: " + runID)
			return exit(1)
		}
		if isValueError(resumeErr) {
			printErr(resumeErr.Error())
			return exit(1)
		}
		console.Print("[red]Resume failed:[/red] " + resumeErr.Error())
		return exit(1)
	}

	if jsonOutput {
		emitWorkflowJSON(workflowRunPayload(state))
		return exitWith(runOutcomeExitCode(string(state.Status)))
	}

	color := runStatusColor(string(state.Status))
	console.Print(fmt.Sprintf("\n[%s]Status: %s[/%s]", color, string(state.Status), color))

	return exitWith(runOutcomeExitCode(string(state.Status)))
}

// ---------------------------------------------------------------------------
// workflow status
// ---------------------------------------------------------------------------

func statusDetailColor(status string) string {
	switch status {
	case "completed":
		return "green"
	case "paused":
		return "yellow"
	case "failed", "aborted":
		return "red"
	case "running":
		return "blue"
	case "created":
		return "dim"
	}
	return "white"
}

func workflowStatus(runID string, jsonOutput bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	engine := NewWorkflowEngine(projectRoot)

	if runID != "" {
		state, err := LoadRunState(runID, projectRoot)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				printErr("Run not found: " + runID)
				return exit(1)
			}
			// Unexpected error: propagate (Python catches only FileNotFoundError).
			return err
		}

		if jsonOutput {
			payload := workflowRunPayload(state)
			payload.Set("created_at", state.CreatedAt)
			payload.Set("updated_at", state.UpdatedAt)
			steps := newOrderedObject()
			for _, sid := range state.StepOrder {
				sd := state.StepResults[sid]
				steps.Set(sid, mapGetStr(sd, "status", "unknown"))
			}
			payload.Set("steps", steps)
			emitWorkflowJSON(payload)
			return nil
		}

		color := statusDetailColor(string(state.Status))
		console.Print("\n[bold cyan]Workflow Run: " + state.RunID + "[/bold cyan]")
		console.Print("  Workflow: " + state.WorkflowID)
		console.Print(fmt.Sprintf("  Status:   [%s]%s[/%s]", color, string(state.Status), color))
		console.Print("  Created:  " + state.CreatedAt)
		console.Print("  Updated:  " + state.UpdatedAt)

		if state.CurrentStepID != "" {
			console.Print("  Current:  " + state.CurrentStepID)
		}

		if len(state.StepOrder) > 0 {
			console.Print(fmt.Sprintf("\n  [bold]Steps (%d):[/bold]", len(state.StepOrder)))
			for _, sid := range state.StepOrder {
				s := mapGetStr(state.StepResults[sid], "status", "unknown")
				sc := stepDotColor(s)
				console.Print(fmt.Sprintf("    [%s]●[/%s] %s: %s", sc, sc, sid, s))
			}
		}
		return nil
	}

	runs, err := engine.ListRuns()
	if err != nil {
		return err
	}

	if jsonOutput {
		payload := newOrderedObject()
		arr := make([]any, 0, len(runs))
		for _, r := range runs {
			ro := newOrderedObject()
			ro.Set("run_id", r["run_id"])
			ro.Set("workflow_id", mapGetOrNil(r, "workflow_id"))
			ro.Set("status", mapGetStr(r, "status", "unknown"))
			ro.Set("updated_at", mapGetOrNil(r, "updated_at"))
			arr = append(arr, ro)
		}
		payload.Set("runs", arr)
		emitWorkflowJSON(payload)
		return nil
	}

	if len(runs) == 0 {
		console.Print("[yellow]No workflow runs found.[/yellow]")
		return nil
	}

	console.Print("\n[bold cyan]Workflow Runs:[/bold cyan]\n")
	for _, run := range runs {
		s := mapGetStr(run, "status", "unknown")
		sc := listRunDotColor(s)
		console.Print(fmt.Sprintf("  [%s]●[/%s] %s  %s  [%s]%s[/%s]  [dim]%s[/dim]",
			sc, sc,
			pyStr(run["run_id"]),
			mapGetStr(run, "workflow_id", "?"),
			sc, s, sc,
			mapGetStr(run, "updated_at", "?"),
		))
	}
	return nil
}

// mapGetOrNil returns m[key] (possibly nil) — the Python m.get(key) with no
// default, yielding JSON null when absent.
func mapGetOrNil(m map[string]any, key string) any {
	if v, ok := m[key]; ok {
		return v
	}
	return nil
}

func stepDotColor(s string) string {
	switch s {
	case "completed":
		return "green"
	case "failed":
		return "red"
	case "paused":
		return "yellow"
	}
	return "white"
}

func listRunDotColor(s string) string {
	switch s {
	case "completed":
		return "green"
	case "failed":
		return "red"
	case "paused":
		return "yellow"
	case "running":
		return "blue"
	}
	return "white"
}

// ---------------------------------------------------------------------------
// workflow list
// ---------------------------------------------------------------------------

func workflowList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	registry := NewWorkflowRegistry(projectRoot)
	installed := registry.List()

	if len(installed) == 0 {
		console.Print("[yellow]No workflows installed.[/yellow]")
		console.Print("\nInstall a workflow with:")
		console.Print("  [cyan]specify workflow add <workflow-id>[/cyan]")
		return nil
	}

	console.Print("\n[bold cyan]Installed Workflows:[/bold cyan]\n")
	for _, wfID := range registry.workflows().Keys() {
		wfData := installed[wfID]
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (%s) v%s",
			mapGetStr(wfData, "name", wfID), wfID, mapGetStr(wfData, "version", "?")))
		desc := mapGetStr(wfData, "description", "")
		if desc != "" {
			console.Print("    " + desc)
		}
		console.Println()
	}
	return nil
}

// ---------------------------------------------------------------------------
// workflow add
// ---------------------------------------------------------------------------

// WorkflowAdd installs a workflow from catalog, URL, or local path. Exported
// because other code references the package-level handler (Python workflow_add).
func WorkflowAdd(source string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	registry := NewWorkflowRegistry(projectRoot)
	workflowsDir := filepath.Join(projectRoot, ".specify", "workflows")
	// Reject a symlinked .specify / .specify/workflows before any write.
	if err := rejectUnsafeDir(filepath.Join(projectRoot, ".specify"), ".specify"); err != nil {
		return err
	}
	if err := rejectUnsafeDir(workflowsDir, ".specify/workflows"); err != nil {
		return err
	}

	validateAndInstallLocal := func(yamlPath, sourceLabel string) error {
		definition, err := WorkflowDefinitionFromYAML(yamlPath)
		if err != nil {
			printErr("Invalid workflow YAML: " + err.Error())
			return exit(1)
		}
		if strings.TrimSpace(definition.ID) == "" {
			printErr("Workflow definition has an empty or missing 'id'")
			return exit(1)
		}
		if errs := ValidateWorkflow(definition); len(errs) > 0 {
			printErr("Workflow validation failed:")
			for _, e := range errs {
				console.Print("  • " + e)
			}
			return exit(1)
		}
		destDir, err := safeWorkflowIDDir(workflowsDir, definition.ID)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			printErr(err.Error())
			return exit(1)
		}
		if err := copyFile(yamlPath, filepath.Join(destDir, "workflow.yml")); err != nil {
			printErr(err.Error())
			return exit(1)
		}
		if err := registry.Add(definition.ID, []Field{
			{Key: "name", Value: definition.Name},
			{Key: "version", Value: definition.Version},
			{Key: "description", Value: definition.Description},
			{Key: "source", Value: sourceLabel},
		}); err != nil {
			printErr(err.Error())
			return exit(1)
		}
		console.Print(fmt.Sprintf("[green]✓[/green] Workflow '%s' (%s) installed", definition.Name, definition.ID))
		return nil
	}

	// Try as URL (http/https).
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return workflowAddFromURL(source, validateAndInstallLocal)
	}

	// Try as a local file/directory.
	if pathExists(source) {
		if isRegularFile(source) && (strings.HasSuffix(source, ".yml") || strings.HasSuffix(source, ".yaml")) {
			return validateAndInstallLocal(source, source)
		} else if isDir(source) {
			wfFile := filepath.Join(source, "workflow.yml")
			if !pathExists(wfFile) {
				printErr("No workflow.yml found in " + source)
				return exit(1)
			}
			return validateAndInstallLocal(wfFile, source)
		}
	}

	// Try from catalog.
	return workflowAddFromCatalog(source, projectRoot, registry, workflowsDir)
}

func workflowAddFromURL(source string, validateAndInstallLocal func(string, string) error) error {
	origSource := source

	srcScheme, srcHost := parseSchemeHost(source)
	srcLoopback := isLoopbackHost(srcHost)
	if srcScheme != "https" && !(srcScheme == "http" && srcLoopback) {
		printErr("Only HTTPS URLs are allowed, except HTTP for localhost.")
		return exit(1)
	}

	var extraHeaders map[string]string
	if ResolveGitHubReleaseAssetURL != nil {
		var hosts []string
		if GitHubProviderHosts != nil {
			hosts = GitHubProviderHosts()
		}
		if resolved := ResolveGitHubReleaseAssetURL(source, 30, hosts); resolved != "" {
			source = resolved
			extraHeaders = map[string]string{"Accept": "application/octet-stream"}
		}
	}

	body, err := downloadWorkflowBody(source, extraHeaders)
	if err != nil {
		if errors.Is(err, errHandledExit1) {
			return exit(1)
		}
		printErr("Failed to download workflow: " + err.Error())
		return exit(1)
	}

	tmp, err := os.CreateTemp("", "*.yml")
	if err != nil {
		printErr("Failed to download workflow: " + err.Error())
		return exit(1)
	}
	tmpPath := tmp.Name()
	_, werr := tmp.Write(body)
	tmp.Close()
	if werr != nil {
		os.Remove(tmpPath)
		printErr("Failed to download workflow: " + werr.Error())
		return exit(1)
	}
	defer os.Remove(tmpPath)
	return validateAndInstallLocal(tmpPath, origSource)
}

// errHandledExit1 flags a download failure whose message was already printed
// (the non-HTTPS redirect case), so the caller exits 1 without printing the
// generic "Failed to download" line — mirroring Python's `except typer.Exit:
// raise` in the URL branch.
var errHandledExit1 = errors.New("handled exit 1")

// downloadWorkflowBody fetches a workflow YAML body, validating the post-redirect
// scheme. On a non-HTTPS redirect it prints the redirect error and returns
// errHandledExit1.
func downloadWorkflowBody(source string, extraHeaders map[string]string) ([]byte, error) {
	if FetchURL == nil {
		return nil, errors.New("HTTP support is not available")
	}
	resp, err := FetchURL(source, 30, extraHeaders)
	if err != nil {
		return nil, err
	}
	defer resp.Close()

	finalURL := resp.GetURL()
	finalScheme, finalHost := parseSchemeHost(finalURL)
	finalLoopback := isLoopbackHost(finalHost)
	if finalScheme != "https" && !(finalScheme == "http" && finalLoopback) {
		printErr("URL redirected to non-HTTPS: " + finalURL)
		return nil, errHandledExit1
	}
	body, err := io.ReadAll(resp)
	if err != nil {
		return nil, err
	}
	return body, nil
}

func workflowAddFromCatalog(source, projectRoot string, registry *WorkflowRegistry, workflowsDir string) error {
	catalog := NewWorkflowCatalog(projectRoot)
	info, err := catalog.GetWorkflowInfo(source)
	if err != nil {
		if isWorkflowCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	if info == nil {
		printErr("Workflow '" + source + "' not found in catalog")
		return exit(1)
	}

	if !mapGetBool(info, "_install_allowed", true) {
		console.Print("[yellow]Warning:[/yellow] Workflow '" + source + "' is from a discovery-only catalog")
		console.Print("Direct installation is not enabled for this catalog source.")
		return exit(1)
	}

	urlVal, hasURL := info["url"]
	if !hasURL || isFalsy(urlVal) {
		printErr("Workflow '" + source + "' does not have an install URL in the catalog")
		return exit(1)
	}
	workflowURL := pyStr(urlVal)

	// Validate URL scheme (HTTPS required, HTTP allowed for localhost only).
	parsedScheme, urlHost := parseSchemeHost(workflowURL)
	isLoopback := isLoopbackHost(urlHost)
	if parsedScheme != "https" && !(parsedScheme == "http" && isLoopback) {
		printErr("Workflow '" + source + "' has an invalid install URL. " +
			"Only HTTPS URLs are allowed, except HTTP for localhost/loopback.")
		return exit(1)
	}

	workflowDir, err := safeWorkflowIDDir(workflowsDir, source)
	if err != nil {
		return err
	}
	workflowFile := filepath.Join(workflowDir, "workflow.yml")

	if downloadErr := catalogDownload(&workflowURL, workflowDir, workflowFile); downloadErr != nil {
		os.RemoveAll(workflowDir)
		printErr(fmt.Sprintf("Failed to install workflow '%s' from catalog: %s", source, downloadErr.Error()))
		return exit(1)
	}

	// Validate the downloaded workflow before registering.
	definition, err := WorkflowDefinitionFromYAML(workflowFile)
	if err != nil {
		os.RemoveAll(workflowDir)
		printErr("Downloaded workflow is invalid: " + err.Error())
		return exit(1)
	}

	if errs := ValidateWorkflow(definition); len(errs) > 0 {
		os.RemoveAll(workflowDir)
		printErr("Downloaded workflow validation failed:")
		for _, e := range errs {
			console.Print("  • " + e)
		}
		return exit(1)
	}

	// Enforce that the workflow's internal ID matches the catalog key.
	if definition.ID != "" && definition.ID != source {
		os.RemoveAll(workflowDir)
		printErr(fmt.Sprintf(
			"Workflow ID in YAML (%s) does not match catalog key (%s). "+
				"The catalog entry may be misconfigured.",
			pyRepr(definition.ID), pyRepr(source)))
		return exit(1)
	}

	name := definition.Name
	if name == "" {
		name = mapGetStr(info, "name", source)
	}
	version := definition.Version
	if version == "" {
		version = mapGetStr(info, "version", "0.0.0")
	}
	description := definition.Description
	if description == "" {
		description = mapGetStr(info, "description", "")
	}
	if err := registry.Add(source, []Field{
		{Key: "name", Value: name},
		{Key: "version", Value: version},
		{Key: "description", Value: description},
		{Key: "source", Value: "catalog"},
		{Key: "catalog_name", Value: mapGetStr(info, "_catalog_name", "")},
		{Key: "url", Value: workflowURL},
	}); err != nil {
		printErr(err.Error())
		return exit(1)
	}
	console.Print("[green]✓[/green] Workflow '" + mapGetStr(info, "name", source) + "' installed from catalog")
	return nil
}

// catalogDownload resolves any GitHub asset URL, creates the install dir, fetches
// the workflow.yml, and re-validates the post-redirect scheme. On a non-HTTPS
// redirect it prints the redirect error and returns an empty-message error so the
// caller's generic "Failed to install ... from catalog:" line follows (mirroring
// the Python quirk where the raised typer.Exit is caught by `except Exception`,
// whose str() is empty). workflowURL is updated in place to the resolved URL.
func catalogDownload(workflowURL *string, workflowDir, workflowFile string) error {
	var extraHeaders map[string]string
	if ResolveGitHubReleaseAssetURL != nil {
		var hosts []string
		if GitHubProviderHosts != nil {
			hosts = GitHubProviderHosts()
		}
		if resolved := ResolveGitHubReleaseAssetURL(*workflowURL, 30, hosts); resolved != "" {
			*workflowURL = resolved
			extraHeaders = map[string]string{"Accept": "application/octet-stream"}
		}
	}

	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		return err
	}
	if FetchURL == nil {
		return errors.New("HTTP support is not available")
	}
	resp, err := FetchURL(*workflowURL, 30, extraHeaders)
	if err != nil {
		return err
	}
	defer resp.Close()

	finalURL := resp.GetURL()
	finalScheme, finalHost := parseSchemeHost(finalURL)
	finalLoopback := isLoopbackHost(finalHost)
	if finalScheme != "https" && !(finalScheme == "http" && finalLoopback) {
		os.RemoveAll(workflowDir)
		printErr(fmt.Sprintf("Workflow redirected to non-HTTPS URL: %s", finalURL))
		return errors.New("")
	}
	body, err := io.ReadAll(resp)
	if err != nil {
		return err
	}
	if err := os.WriteFile(workflowFile, body, 0o644); err != nil {
		return err
	}
	return nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// ---------------------------------------------------------------------------
// workflow remove
// ---------------------------------------------------------------------------

// WorkflowRemove uninstalls a workflow. Exported package-level handler
// (Python workflow_remove).
func WorkflowRemove(workflowID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	workflowsDir := filepath.Join(projectRoot, ".specify", "workflows")
	if err := validateWorkflowIDOrExit(workflowID); err != nil {
		return err
	}

	registry := NewWorkflowRegistry(projectRoot)

	if !registry.IsInstalled(workflowID) {
		printErr("Workflow '" + workflowID + "' is not installed")
		return exit(1)
	}

	workflowDirUnresolved := filepath.Join(workflowsDir, workflowID)
	safeID := escapeMarkup(workflowID)
	if isSymlink(workflowDirUnresolved) {
		printErr("Refusing to remove symlinked .specify/workflows/" + safeID)
		return exit(1)
	}

	workflowDir := resolvePath(workflowDirUnresolved)
	rel, relErr := filepath.Rel(resolvePath(workflowsDir), workflowDir)
	if relErr != nil || rel != workflowID {
		printErr("Invalid workflow ID: " + escapeMarkup(pyRepr(workflowID)))
		return exit(1)
	}

	if pathExists(workflowDir) && !isDir(workflowDir) {
		printErr(".specify/workflows/" + safeID + " exists but is not a directory")
		return exit(1)
	}

	if pathExists(workflowDir) {
		if err := os.RemoveAll(workflowDir); err != nil {
			printErr(fmt.Sprintf("Failed to remove workflow directory %s: %s", workflowDir, err))
			return exit(1)
		}
	}

	if _, err := registry.Remove(workflowID); err != nil {
		printErr(err.Error())
		return exit(1)
	}
	console.Print("[green]✓[/green] Workflow '" + workflowID + "' removed")
	return nil
}

// ---------------------------------------------------------------------------
// workflow search
// ---------------------------------------------------------------------------

func workflowSearch(query, tag string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewWorkflowCatalog(projectRoot)

	results, err := catalog.Search(query, tag)
	if err != nil {
		if isWorkflowCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	if len(results) == 0 {
		console.Print("[yellow]No workflows found.[/yellow]")
		return nil
	}

	console.Print(fmt.Sprintf("\n[bold cyan]Workflows (%d):[/bold cyan]\n", len(results)))
	for _, wf := range results {
		name := mapGetStr(wf, "name", mapGetStr(wf, "id", "?"))
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (%s) v%s",
			name, mapGetStr(wf, "id", "?"), mapGetStr(wf, "version", "?")))
		desc := mapGetStr(wf, "description", "")
		if desc != "" {
			console.Print("    " + desc)
		}
		if tags := stringList(wf["tags"]); len(tags) > 0 {
			console.Print("    [dim]Tags: " + strings.Join(tags, ", ") + "[/dim]")
		}
		console.Println()
	}
	return nil
}

// stringList maps a YAML list to []string via str() on each element; a non-list
// yields nil (Python wf.get("tags", [])).
func stringList(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, len(arr))
	for i, e := range arr {
		out[i] = pyStr(e)
	}
	return out
}

// ---------------------------------------------------------------------------
// workflow info
// ---------------------------------------------------------------------------

func workflowInfo(workflowID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}

	registry := NewWorkflowRegistry(projectRoot)
	installed := registry.Get(workflowID)

	engine := NewWorkflowEngine(projectRoot)

	definition, loadErr := engine.LoadWorkflow(workflowID)
	if loadErr != nil {
		if !errors.Is(loadErr, fs.ErrNotExist) {
			// Python catches only FileNotFoundError here; other errors
			// (e.g. an invalid local workflow) propagate.
			return loadErr
		}
		// Local workflow definition not found on disk; fall back to
		// catalog/registry lookup below.
		definition = nil
	}

	if definition != nil {
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s)", definition.Name, definition.ID))
		console.Print("  Version:     " + definition.Version)
		if definition.Author != "" {
			console.Print("  Author:      " + definition.Author)
		}
		if definition.Description != "" {
			console.Print("  Description: " + definition.Description)
		}
		if definition.DefaultIntegration != "" {
			console.Print("  Integration: " + definition.DefaultIntegration)
		}
		if installed != nil {
			console.Print("  [green]Installed[/green]")
		}

		if len(definition.InputsOrder) > 0 {
			console.Print("\n  [bold]Inputs:[/bold]")
			for _, name := range definition.InputsOrder {
				inp, ok := definition.Inputs[name].(map[string]any)
				if !ok {
					continue
				}
				req := "optional"
				if mapGetBool(inp, "required", false) {
					req = "required"
				}
				console.Print(fmt.Sprintf("    %s (%s) — %s", name, mapGetStr(inp, "type", "string"), req))
			}
		}

		if len(definition.Steps) > 0 {
			console.Print(fmt.Sprintf("\n  [bold]Steps (%d):[/bold]", len(definition.Steps)))
			for _, step := range definition.Steps {
				stype := mapGetStr(step, "type", "command")
				console.Print(fmt.Sprintf("    → %s [%s]", mapGetStr(step, "id", "?"), stype))
			}
		}
		return nil
	}

	catalog := NewWorkflowCatalog(projectRoot)
	info, catErr := catalog.GetWorkflowInfo(workflowID)
	if catErr != nil {
		info = nil
	}

	if info != nil {
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s)", mapGetStr(info, "name", workflowID), workflowID))
		console.Print("  Version:     " + mapGetStr(info, "version", "?"))
		if mapGetStr(info, "description", "") != "" {
			console.Print("  Description: " + mapGetStr(info, "description", ""))
		}
		if tags := stringList(info["tags"]); len(tags) > 0 {
			console.Print("  Tags:        " + strings.Join(tags, ", "))
		}
		console.Print("  [yellow]Not installed[/yellow]")
		return nil
	}
	printErr("Workflow '" + workflowID + "' not found")
	return exit(1)
}

// ---------------------------------------------------------------------------
// workflow catalog subcommands
// ---------------------------------------------------------------------------

func workflowCatalogList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewWorkflowCatalog(projectRoot)

	configs, err := catalog.GetCatalogConfigs()
	if err != nil {
		if isWorkflowCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	console.Print("\n[bold cyan]Workflow Catalog Sources:[/bold cyan]\n")
	for i, cfg := range configs {
		installStatus := "[yellow]discovery only[/yellow]"
		if mapGetBool(cfg, "install_allowed", false) {
			installStatus = "[green]install allowed[/green]"
		}
		console.Print(fmt.Sprintf("  [%d] [bold]%s[/bold] — %s", i, mapGetStr(cfg, "name", ""), installStatus))
		console.Print("      " + mapGetStr(cfg, "url", ""))
		if mapGetStr(cfg, "description", "") != "" {
			console.Print("      [dim]" + mapGetStr(cfg, "description", "") + "[/dim]")
		}
		console.Println()
	}
	return nil
}

func workflowCatalogAdd(urlArg, name string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewWorkflowCatalog(projectRoot)
	if err := catalog.AddCatalog(urlArg, name); err != nil {
		if isWorkflowCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Catalog source added: " + urlArg)
	return nil
}

func workflowCatalogRemove(index int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewWorkflowCatalog(projectRoot)
	removedName, err := catalog.RemoveCatalog(index)
	if err != nil {
		if isWorkflowCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Catalog source '" + removedName + "' removed")
	return nil
}

// ---------------------------------------------------------------------------
// workflow step subcommands
// ---------------------------------------------------------------------------

func workflowStepList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	specifyDir := filepath.Join(projectRoot, ".specify")

	installed := map[string]map[string]any{}
	var installedOrder []string
	if isDir(specifyDir) {
		registry := NewStepRegistry(projectRoot)
		installed = registry.List()
		if v, ok := registry.Data.Get("steps"); ok {
			if o, ok := v.(*orderedObject); ok {
				installedOrder = o.Keys()
			}
		}
	}

	console.Print("\n[bold cyan]Installed Step Types:[/bold cyan]\n")

	var builtIn []string
	for _, key := range RegisteredStepKinds() {
		if _, ok := installed[key]; !ok {
			builtIn = append(builtIn, key)
		}
	}
	if len(builtIn) > 0 {
		console.Print("  [bold]Built-in:[/bold]")
		for _, key := range builtIn {
			console.Print("    • " + key)
		}
		console.Println()
	}

	if len(installed) > 0 {
		console.Print("  [bold]Custom (installed):[/bold]")
		for _, key := range sortedStrings(installedOrder) {
			meta := installed[key]
			if meta == nil {
				meta = map[string]any{}
			}
			name := mapGetStr(meta, "name", key)
			version := mapGetStr(meta, "version", "?")
			console.Print(fmt.Sprintf("    • [bold]%s[/bold] (%s) v%s", name, key, version))
		}
		console.Println()
	}

	if len(builtIn) == 0 && len(installed) == 0 {
		console.Print("[yellow]No step types found.[/yellow]")
	}

	if isDir(specifyDir) {
		console.Print("  Install a new step type with: [cyan]specify workflow step add <id>[/cyan]")
	}
	return nil
}

// sortedStrings returns a sorted copy of keys (Python sorted(installed)).
func sortedStrings(keys []string) []string {
	out := append([]string(nil), keys...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1] > out[j]; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

var reservedStepIDs = map[string]bool{".cache": true, "step-registry.json": true}

var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

const windowsInvalidChars = `<>:"|?*`

// validateStepIDOrExit validates that stepID is a single safe path component.
// Mirrors _validate_step_id_or_exit.
func validateStepIDOrExit(stepID string) error {
	stem := ""
	if stepID != "" {
		stem = strings.ToLower(strings.SplitN(stepID, ".", 2)[0])
	}
	hasInvalidChar := strings.ContainsAny(stepID, windowsInvalidChars)
	hasControl := false
	for _, c := range stepID {
		if c < 32 {
			hasControl = true
			break
		}
	}
	if stepID == "" ||
		strings.TrimSpace(stepID) == "" ||
		stepID != strings.TrimSpace(stepID) ||
		strings.Contains(stepID, "/") ||
		strings.Contains(stepID, "\\") ||
		stepID == "." || stepID == ".." ||
		strings.HasPrefix(stepID, ".") ||
		strings.HasSuffix(stepID, ".") ||
		strings.HasSuffix(stepID, " ") ||
		reservedStepIDs[strings.ToLower(stepID)] ||
		windowsReservedNames[stem] ||
		hasInvalidChar ||
		hasControl {
		printErr(fmt.Sprintf("Invalid step id '%s': must be a single safe "+
			"path component (no separators, no leading dot, not a reserved name, "+
			"no invalid filename characters)", stepID))
		return exit(1)
	}
	return nil
}

// resolveStepsBaseDirOrExit resolves .specify/workflows/steps while refusing
// symlinked parent directories. Mirrors _resolve_steps_base_dir_or_exit.
func resolveStepsBaseDirOrExit(projectRoot string) (string, error) {
	projectRootResolved := resolvePath(projectRoot)
	stepsBaseDirUnresolved := filepath.Join(projectRoot, ".specify", "workflows", "steps")

	current := projectRoot
	for _, part := range []string{".specify", "workflows", "steps"} {
		current = filepath.Join(current, part)
		if isSymlink(current) {
			printErr("Refusing to use symlinked step directory '" + current + "'")
			return "", exit(1)
		}
		if pathExists(current) && !isDir(current) {
			printErr("Step directory path is not a directory: '" + current + "'")
			return "", exit(1)
		}
	}

	stepsBaseDir := resolvePath(stepsBaseDirUnresolved)
	rel, err := filepath.Rel(projectRootResolved, stepsBaseDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		printErr("Step directory escapes project root: '" + stepsBaseDir + "'")
		return "", exit(1)
	}
	return stepsBaseDir, nil
}

// WorkflowStepAdd installs a custom step type from the step catalog. Exported
// package-level handler (Python workflow_step_add).
func WorkflowStepAdd(stepID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}

	catalog := NewStepCatalog(projectRoot)
	info, err := catalog.GetStepInfo(stepID)
	if err != nil {
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	if info == nil {
		printErr("Step type '" + stepID + "' not found in catalog")
		return exit(1)
	}

	if !mapGetBool(info, "_install_allowed", true) {
		console.Print("[yellow]Warning:[/yellow] Step type '" + stepID + "' is from a discovery-only catalog")
		console.Print("Direct installation is not enabled for this catalog source.")
		return exit(1)
	}

	// Reject step IDs that collide with built-in step types.
	if GetStep(stepID) != nil {
		printErr("Step type '" + stepID + "' conflicts with a built-in step type")
		return exit(1)
	}

	registry := NewStepRegistry(projectRoot)
	if registry.IsInstalled(stepID) {
		printErr("Step type '" + stepID + "' is already installed. " +
			"Remove it first with: [cyan]specify workflow step remove " + stepID + "[/cyan]")
		return exit(1)
	}

	stepYMLURL := mapGetStr(info, "step_yml_url", "")
	if stepYMLURL == "" {
		stepYMLURL = mapGetStr(info, "url", "")
	}
	if stepYMLURL == "" {
		printErr("Catalog entry for '" + stepID + "' has no URL")
		return exit(1)
	}

	// Derive __init__.py URL: replace trailing step.yml with __init__.py,
	// or use explicit init_url if provided.
	initURL := mapGetStr(info, "init_url", "")
	if initURL == "" {
		if strings.HasSuffix(stepYMLURL, "step.yml") {
			initURL = stepYMLURL[:len(stepYMLURL)-len("step.yml")] + "__init__.py"
		} else {
			printErr("Cannot derive __init__.py URL from '" + stepYMLURL + "'. " +
				"Catalog entry should provide 'init_url' or a 'url' ending in 'step.yml'.")
			return exit(1)
		}
	}

	if err := validateStepIDOrExit(stepID); err != nil {
		return err
	}

	stepsBaseDir, err := resolveStepsBaseDirOrExit(projectRoot)
	if err != nil {
		return err
	}
	stepDir := resolvePath(filepath.Join(stepsBaseDir, stepID))
	rel, relErr := filepath.Rel(stepsBaseDir, stepDir)
	if relErr != nil || rel != stepID {
		printErr("Invalid step id '" + stepID + "'")
		return exit(1)
	}

	// Refuse if step_dir already exists.
	if pathExists(stepDir) {
		printErr("Step directory already exists at '" + stepDir + "'. " +
			"Remove it manually or use: [cyan]specify workflow step remove " + stepID + "[/cyan]")
		return exit(1)
	}

	// Create steps_base_dir now so the staging temp dir is on the same
	// filesystem, enabling a truly atomic rename below.
	if err := os.MkdirAll(stepsBaseDir, 0o755); err != nil {
		printErr("Failed to create staging directory: " + err.Error())
		return exit(1)
	}
	tmpPath, err := os.MkdirTemp(stepsBaseDir, "speckit_step_tmp_")
	if err != nil {
		printErr("Failed to create staging directory: " + err.Error())
		return exit(1)
	}
	defer os.RemoveAll(tmpPath)

	stepMeta, typeKey, err := stepAddStage(info, stepID, stepYMLURL, initURL, tmpPath, stepDir)
	if err != nil {
		return err
	}

	stepName := mapGetStr(info, "name", "")
	if stepName == "" {
		stepName = stepID
	}
	stepVersion := mapGetStr(info, "version", "")
	if stepVersion == "" {
		stepVersion = mapGetStr(stepMeta, "version", "")
	}
	if stepVersion == "" {
		stepVersion = "0.0.0"
	}

	registry = NewStepRegistry(projectRoot)
	if err := registry.Add(stepID, []Field{
		{Key: "name", Value: stepName},
		{Key: "version", Value: stepVersion},
		{Key: "description", Value: mapGetStr(info, "description", mapGetStr(stepMeta, "description", ""))},
		{Key: "author", Value: mapGetStr(info, "author", mapGetStr(stepMeta, "author", ""))},
		{Key: "source", Value: "catalog"},
		{Key: "catalog_name", Value: mapGetStr(info, "_catalog_name", "")},
		{Key: "type_key", Value: typeKey},
	}); err != nil {
		// Roll back the just-installed directory.
		os.RemoveAll(stepDir)
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		printErr(err.Error())
		return exit(1)
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Step type '%s' (%s) installed", stepName, stepID))
	console.Print("  Use [cyan]specify workflow step list[/cyan] to verify the installation.")
	return nil
}

// stepAddStage downloads and validates step files into the staging dir, then
// atomically renames it to stepDir. Returns the parsed step.yml "step" mapping
// and its type_key. Mirrors the staging block of workflow_step_add.
func stepAddStage(info map[string]any, stepID, stepYMLURL, initURL, tmpPath, stepDir string) (map[string]any, string, error) {
	stepYMLContent, err := safeFetchStep(stepYMLURL)
	if err != nil {
		printErr("Failed to download step files: " + err.Error())
		return nil, "", exit(1)
	}
	initPyContent, err := safeFetchStep(initURL)
	if err != nil {
		printErr("Failed to download step files: " + err.Error())
		return nil, "", exit(1)
	}

	// Validate step.yml.
	var metaRaw any
	if err := yaml.Unmarshal(stepYMLContent, &metaRaw); err != nil {
		printErr("Invalid step.yml: " + err.Error())
		return nil, "", exit(1)
	}
	if metaRaw == nil {
		metaRaw = map[string]any{}
	}
	meta, ok := asStringMap(metaRaw)
	if !ok {
		printErr("step.yml must be a YAML mapping")
		return nil, "", exit(1)
	}
	stepMetaRaw, hasStep := meta["step"]
	if !hasStep {
		stepMetaRaw = map[string]any{}
	}
	stepMeta, ok := asStringMap(stepMetaRaw)
	if !ok {
		printErr("step.yml 'step' field must be a mapping")
		return nil, "", exit(1)
	}
	typeKey := mapGetStr(stepMeta, "type_key", "")
	if typeKey == "" {
		printErr("step.yml missing 'step.type_key' field")
		return nil, "", exit(1)
	}
	if typeKey != stepID {
		printErr(fmt.Sprintf("step.yml type_key (%s) does not match catalog ID (%s)", pyRepr(typeKey), pyRepr(stepID)))
		return nil, "", exit(1)
	}

	// Write the two required files.
	if err := os.WriteFile(filepath.Join(tmpPath, "step.yml"), stepYMLContent, 0o644); err != nil {
		printErr("Failed to write step files to staging directory: " + err.Error())
		return nil, "", exit(1)
	}
	if err := os.WriteFile(filepath.Join(tmpPath, "__init__.py"), initPyContent, 0o644); err != nil {
		printErr("Failed to write step files to staging directory: " + err.Error())
		return nil, "", exit(1)
	}

	// Optionally download extra package files declared in the catalog entry.
	extraFilesRaw, hasExtra := info["extra_files"]
	var extraFiles map[string]any
	if hasExtra && extraFilesRaw != nil {
		if m, ok := asStringMap(extraFilesRaw); ok {
			extraFiles = m
		} else {
			console.Print("[yellow]Warning:[/yellow] Catalog entry 'extra_files' is not a mapping; " +
				"additional package files will not be downloaded.")
			extraFiles = map[string]any{}
		}
	}
	if err := stepAddExtraFiles(extraFiles, tmpPath); err != nil {
		return nil, "", err
	}

	// Atomically rename the staging directory to the final location.
	if err := os.Rename(tmpPath, stepDir); err != nil {
		printErr("Failed to install step '" + stepID + "': " + err.Error())
		return nil, "", exit(1)
	}
	return stepMeta, typeKey, nil
}

// stepAddExtraFiles downloads and writes the catalog entry's extra_files with
// path-traversal validation. Mirrors the extra_files loop in workflow_step_add.
func stepAddExtraFiles(extraFiles map[string]any, tmpPath string) error {
	if len(extraFiles) == 0 {
		return nil
	}
	resolvedBase := resolvePath(tmpPath)
	// Preserve YAML mapping order for deterministic behaviour.
	for _, relPath := range orderedExtraKeys(extraFiles) {
		fileURL := extraFiles[relPath]
		if strings.TrimSpace(relPath) == "" {
			printErr("Catalog entry 'extra_files' contains an empty or non-string path key")
			return exit(1)
		}
		if relPath == "step.yml" || relPath == "__init__.py" {
			continue // already written
		}
		parts := strings.Split(filepath.ToSlash(relPath), "/")
		if len(parts) == 0 {
			printErr("extra_files path '" + relPath + "' is not a valid relative file path")
			return exit(1)
		}
		invalid := false
		for _, seg := range parts {
			if seg == "" || seg == "." || seg == ".." {
				invalid = true
				break
			}
		}
		if invalid {
			printErr("extra_files path '" + relPath + "' is not a valid relative file path")
			return exit(1)
		}
		fileURLStr, ok := fileURL.(string)
		if !ok || strings.TrimSpace(fileURLStr) == "" {
			printErr("extra_files entry '" + relPath + "' has an empty or non-string URL")
			return exit(1)
		}
		dest := resolvePath(filepath.Join(tmpPath, relPath))
		rel, relErr := filepath.Rel(resolvedBase, dest)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			printErr("extra_files path '" + relPath + "' is outside the step package directory")
			return exit(1)
		}
		fileContent, err := safeFetchStep(fileURLStr)
		if err != nil {
			printErr("Failed to download extra file '" + relPath + "': " + err.Error())
			return exit(1)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			printErr("Failed to write extra file '" + relPath + "': " + err.Error())
			return exit(1)
		}
		if err := os.WriteFile(dest, fileContent, 0o644); err != nil {
			printErr("Failed to write extra file '" + relPath + "': " + err.Error())
			return exit(1)
		}
	}
	return nil
}

// orderedExtraKeys returns extra_files keys. A Go map loses YAML order; keys are
// returned sorted for deterministic output (the Python dict preserved YAML
// order, an inherent limitation of decoding into a Go map here).
func orderedExtraKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return sortedStrings(keys)
}

// safeFetchStep fetches url over HTTPS (or HTTP for localhost/127.0.0.1/::1),
// re-validating after redirects. Mirrors the _safe_fetch closure in
// workflow_step_add.
func safeFetchStep(rawurl string) ([]byte, error) {
	scheme, host := parseSchemeHost(rawurl)
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return nil, fmt.Errorf("Refusing to fetch from non-HTTPS URL: %s", rawurl)
	}
	if host == "" {
		return nil, fmt.Errorf("Refusing to fetch from URL with no hostname: %s", rawurl)
	}
	if FetchURL == nil {
		return nil, errors.New("HTTP support is not available")
	}
	resp, err := FetchURL(rawurl, 30, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Close()
	finalURL := resp.GetURL()
	finalScheme, finalHost := parseSchemeHost(finalURL)
	finalIsLocalhost := finalHost == "localhost" || finalHost == "127.0.0.1" || finalHost == "::1"
	if finalScheme != "https" && !(finalScheme == "http" && finalIsLocalhost) {
		return nil, fmt.Errorf("Redirect to non-HTTPS URL: %s", finalURL)
	}
	if finalHost == "" {
		return nil, fmt.Errorf("Redirect to URL with no hostname: %s", finalURL)
	}
	return io.ReadAll(resp)
}

// WorkflowStepRemove uninstalls a custom step type. Exported package-level
// handler (Python workflow_step_remove).
func WorkflowStepRemove(stepID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}

	if err := validateStepIDOrExit(stepID); err != nil {
		return err
	}

	registry := NewStepRegistry(projectRoot)
	inRegistry := registry.IsInstalled(stepID)

	stepsBaseDir, err := resolveStepsBaseDirOrExit(projectRoot)
	if err != nil {
		return err
	}
	stepDir := resolvePath(filepath.Join(stepsBaseDir, stepID))
	rel, relErr := filepath.Rel(stepsBaseDir, stepDir)
	if relErr != nil || rel != stepID {
		printErr("Invalid step id '" + stepID + "'")
		return exit(1)
	}

	dirExists := pathExists(stepDir)

	if !inRegistry && !dirExists {
		printErr("Step type '" + stepID + "' is not installed")
		return exit(1)
	}

	if !inRegistry && dirExists {
		console.Print("[yellow]Warning:[/yellow] '" + stepID + "' has no registry entry " +
			"(registry may have been reset). Removing the orphaned directory.")
	}

	if dirExists && !inRegistry {
		if err := os.RemoveAll(stepDir); err != nil {
			printErr(fmt.Sprintf("Failed to remove step directory %s: %s", stepDir, err))
			return exit(1)
		}
	} else if inRegistry {
		// Capture the original ordered registry node so it can be restored
		// verbatim (preserving key order and timestamps) if the directory
		// delete later fails.
		var origNode any
		if sv, ok := registry.Data.Get("steps"); ok {
			if so, ok := sv.(*orderedObject); ok {
				origNode, _ = so.Get(stepID)
			}
		}
		if _, err := registry.Remove(stepID); err != nil {
			printErr(err.Error())
			return exit(1)
		}
		if dirExists {
			if err := os.RemoveAll(stepDir); err != nil {
				// Restore the original registry entry verbatim.
				if origNode != nil {
					if restoreErr := restoreStepEntry(registry, stepID, origNode); restoreErr != nil {
						console.Print("[yellow]Warning:[/yellow] Failed to restore registry entry for '" +
							stepID + "' after directory removal failure: " + restoreErr.Error())
					}
				}
				printErr(fmt.Sprintf("Failed to remove step directory %s: %s", stepDir, err))
				return exit(1)
			}
		}
	}
	console.Print("[green]✓[/green] Step type '" + stepID + "' uninstalled")
	return nil
}

// restoreStepEntry re-inserts the captured registry node and saves, bypassing
// Add() so timestamps are not overwritten. Mirrors the rollback in
// workflow_step_remove (registry.data["steps"][step_id] = ...; registry.save()).
func restoreStepEntry(registry *StepRegistry, stepID string, node any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	sv, ok := registry.Data.Get("steps")
	if !ok {
		return errors.New("steps object missing")
	}
	so, ok := sv.(*orderedObject)
	if !ok {
		return errors.New("steps object invalid")
	}
	so.Set(stepID, node)
	return registry.Save()
}

func workflowStepSearch(query string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}

	catalog := NewStepCatalog(projectRoot)
	results, err := catalog.Search(query)
	if err != nil {
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	if len(results) == 0 {
		if query != "" {
			console.Print("[yellow]No step types found matching '" + query + "'.[/yellow]")
		} else {
			console.Print("[yellow]No step types found in catalog.[/yellow]")
		}
		return nil
	}

	console.Print(fmt.Sprintf("\n[bold cyan]Step Types (%d):[/bold cyan]\n", len(results)))
	for _, step := range results {
		installNote := ""
		if !mapGetBool(step, "_install_allowed", true) {
			installNote = " [dim](discovery only)[/dim]"
		}
		name := mapGetStr(step, "name", mapGetStr(step, "id", "?"))
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (%s) v%s%s",
			name, mapGetStr(step, "id", "?"), mapGetStr(step, "version", "?"), installNote))
		desc := mapGetStr(step, "description", "")
		if desc != "" {
			console.Print("    " + desc)
		}
		console.Println()
	}
	return nil
}

func workflowStepInfo(stepID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}

	registry := NewStepRegistry(projectRoot)
	installedMeta := registry.Get(stepID)

	builtinStep := GetStep(stepID)
	isBuiltin := builtinStep != nil && installedMeta == nil

	if isBuiltin {
		console.Print("\n[bold cyan]" + stepID + "[/bold cyan] [dim](built-in)[/dim]")
		console.Print("  Type key: " + stepID)
		console.Print("  [green]Built-in step type[/green]")
		return nil
	}

	if installedMeta != nil {
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s)", mapGetStr(installedMeta, "name", stepID), stepID))
		console.Print("  Version:     " + mapGetStr(installedMeta, "version", "?"))
		if mapGetStr(installedMeta, "author", "") != "" {
			console.Print("  Author:      " + mapGetStr(installedMeta, "author", ""))
		}
		if mapGetStr(installedMeta, "description", "") != "" {
			console.Print("  Description: " + mapGetStr(installedMeta, "description", ""))
		}
		console.Print("  [green]Installed[/green]")
		return nil
	}

	catalog := NewStepCatalog(projectRoot)
	info, catErr := catalog.GetStepInfo(stepID)
	if catErr != nil {
		info = nil
	}

	if info != nil {
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s)", mapGetStr(info, "name", stepID), stepID))
		console.Print("  Version:     " + mapGetStr(info, "version", "?"))
		if mapGetStr(info, "author", "") != "" {
			console.Print("  Author:      " + mapGetStr(info, "author", ""))
		}
		if mapGetStr(info, "description", "") != "" {
			console.Print("  Description: " + mapGetStr(info, "description", ""))
		}
		console.Print("  [yellow]Not installed[/yellow]")
		console.Print("\n  Install with: [cyan]specify workflow step add " + stepID + "[/cyan]")
		return nil
	}
	printErr("Step type '" + stepID + "' not found")
	return exit(1)
}

func workflowStepCatalogList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewStepCatalog(projectRoot)

	configs, err := catalog.GetCatalogConfigs()
	if err != nil {
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}

	console.Print("\n[bold cyan]Step Catalog Sources:[/bold cyan]\n")
	for i, cfg := range configs {
		installStatus := "[yellow]discovery only[/yellow]"
		if mapGetBool(cfg, "install_allowed", false) {
			installStatus = "[green]install allowed[/green]"
		}
		console.Print(fmt.Sprintf("  [%d] [bold]%s[/bold] — %s", i, mapGetStr(cfg, "name", ""), installStatus))
		console.Print("      " + mapGetStr(cfg, "url", ""))
		if mapGetStr(cfg, "description", "") != "" {
			console.Print("      [dim]" + mapGetStr(cfg, "description", "") + "[/dim]")
		}
		console.Println()
	}
	return nil
}

func workflowStepCatalogAdd(urlArg, name string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewStepCatalog(projectRoot)
	if err := catalog.AddCatalog(urlArg, name); err != nil {
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Step catalog source added: " + urlArg)
	return nil
}

func workflowStepCatalogRemove(index int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewStepCatalog(projectRoot)
	removedName, err := catalog.RemoveCatalog(index)
	if err != nil {
		if isStepCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Step catalog source '" + removedName + "' removed")
	return nil
}

// ---------------------------------------------------------------------------
// Command tree construction
// ---------------------------------------------------------------------------

// parseIndexArg parses a required integer index argument, mirroring Typer's
// automatic int conversion for the catalog-remove commands.
func parseIndexArg(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		printErr(fmt.Sprintf("Invalid value for index: %s is not a valid integer", pyRepr(s)))
		return 0, exit(2)
	}
	return n, nil
}

// NewWorkflowCommand builds the full `workflow` command group, mirroring the
// Python Typer workflow_app (with the nested catalog, step, and step catalog
// groups). It exposes list/run/resume/status/add/remove/search/info and the
// catalog + step subtrees, matching every Python subcommand, flag, help string,
// and output line.
//
// Wiring note: for the eleven built-in step types to be registered (Python
// _register_builtin_steps), the consuming package must blank-import the steps
// package — `import _ "github.com/sorins/go-speckit/internal/workflows/steps"` —
// because that import cannot live in package workflows without forming an import
// cycle (steps imports workflows). See the file header.
func NewWorkflowCommand() *cobra.Command {
	workflowCmd := &cobra.Command{
		Use:           "workflow",
		Short:         "Manage and run automation workflows",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// workflow run
	{
		var inputs []string
		var jsonOutput bool
		runCmd := &cobra.Command{
			Use:   "run <source>",
			Short: "Run a workflow from an installed ID or local YAML path.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return workflowRun(args[0], inputs, jsonOutput)
			},
		}
		runCmd.Flags().StringArrayVarP(&inputs, "input", "i", nil, "Input values as key=value pairs")
		runCmd.Flags().BoolVar(&jsonOutput, "json", false,
			"Emit the run outcome as a single JSON object instead of formatted text.")
		workflowCmd.AddCommand(runCmd)
	}

	// workflow resume
	{
		var inputs []string
		var jsonOutput bool
		resumeCmd := &cobra.Command{
			Use:   "resume <run_id>",
			Short: "Resume a paused or failed workflow run.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return workflowResume(args[0], inputs, jsonOutput)
			},
		}
		resumeCmd.Flags().StringArrayVarP(&inputs, "input", "i", nil, "Updated input values as key=value pairs")
		resumeCmd.Flags().BoolVar(&jsonOutput, "json", false,
			"Emit the resume outcome as a single JSON object instead of formatted text.")
		workflowCmd.AddCommand(resumeCmd)
	}

	// workflow status
	{
		var jsonOutput bool
		statusCmd := &cobra.Command{
			Use:   "status [run_id]",
			Short: "Show workflow run status.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				runID := ""
				if len(args) > 0 {
					runID = args[0]
				}
				return workflowStatus(runID, jsonOutput)
			},
		}
		statusCmd.Flags().BoolVar(&jsonOutput, "json", false,
			"Emit run status as a single JSON object instead of formatted text.")
		workflowCmd.AddCommand(statusCmd)
	}

	// workflow list
	workflowCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List installed workflows.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowList() },
	})

	// workflow add
	workflowCmd.AddCommand(&cobra.Command{
		Use:   "add <source>",
		Short: "Install a workflow from catalog, URL, or local path.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return WorkflowAdd(args[0]) },
	})

	// workflow remove
	workflowCmd.AddCommand(&cobra.Command{
		Use:   "remove <workflow_id>",
		Short: "Uninstall a workflow.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return WorkflowRemove(args[0]) },
	})

	// workflow search
	{
		var tag string
		searchCmd := &cobra.Command{
			Use:   "search [query]",
			Short: "Search workflow catalogs.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				query := ""
				if len(args) > 0 {
					query = args[0]
				}
				return workflowSearch(query, tag)
			},
		}
		searchCmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
		workflowCmd.AddCommand(searchCmd)
	}

	// workflow info
	workflowCmd.AddCommand(&cobra.Command{
		Use:   "info <workflow_id>",
		Short: "Show workflow details and step graph.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowInfo(args[0]) },
	})

	// workflow catalog ...
	workflowCmd.AddCommand(newWorkflowCatalogCommand())

	// workflow step ...
	workflowCmd.AddCommand(newWorkflowStepCommand())

	return workflowCmd
}

func newWorkflowCatalogCommand() *cobra.Command {
	catalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage workflow catalogs",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured workflow catalog sources.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowCatalogList() },
	})

	{
		var name string
		addCmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Add a workflow catalog source.",
			Args:  cobra.ExactArgs(1),
			RunE:  func(cmd *cobra.Command, args []string) error { return workflowCatalogAdd(args[0], name) },
		}
		addCmd.Flags().StringVar(&name, "name", "", "Catalog name")
		catalogCmd.AddCommand(addCmd)
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "remove <index>",
		Short: "Remove a workflow catalog source by index.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index, err := parseIndexArg(args[0])
			if err != nil {
				return err
			}
			return workflowCatalogRemove(index)
		},
	})

	return catalogCmd
}

func newWorkflowStepCommand() *cobra.Command {
	stepCmd := &cobra.Command{
		Use:           "step",
		Short:         "Manage workflow step types",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	stepCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List installed step types (built-in and custom).",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowStepList() },
	})

	stepCmd.AddCommand(&cobra.Command{
		Use:   "add <step_id>",
		Short: "Install a custom step type from the step catalog.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return WorkflowStepAdd(args[0]) },
	})

	stepCmd.AddCommand(&cobra.Command{
		Use:   "remove <step_id>",
		Short: "Uninstall a custom step type.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return WorkflowStepRemove(args[0]) },
	})

	stepCmd.AddCommand(&cobra.Command{
		Use:   "search [query]",
		Short: "Search the step type catalog.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := ""
			if len(args) > 0 {
				query = args[0]
			}
			return workflowStepSearch(query)
		},
	})

	stepCmd.AddCommand(&cobra.Command{
		Use:   "info <step_id>",
		Short: "Show details for a step type.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowStepInfo(args[0]) },
	})

	// workflow step catalog ...
	stepCatalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage step catalogs",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	stepCatalogCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured step catalog sources.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return workflowStepCatalogList() },
	})

	{
		var name string
		addCmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Add a step catalog source.",
			Args:  cobra.ExactArgs(1),
			RunE:  func(cmd *cobra.Command, args []string) error { return workflowStepCatalogAdd(args[0], name) },
		}
		addCmd.Flags().StringVar(&name, "name", "", "Catalog name")
		stepCatalogCmd.AddCommand(addCmd)
	}

	stepCatalogCmd.AddCommand(&cobra.Command{
		Use:   "remove <index>",
		Short: "Remove a step catalog source by index.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index, err := parseIndexArg(args[0])
			if err != nil {
				return err
			}
			return workflowStepCatalogRemove(index)
		},
	})

	stepCmd.AddCommand(stepCatalogCmd)

	return stepCmd
}
