// Package workflows implements the workflow engine for multi-step, resumable
// automation workflows.
//
// This file is a faithful Go port of
// src/specify_cli/workflows/base.py from the Python spec-kit CLI. It provides:
//
//   - StepBase   — the contract every step type must implement.
//   - StepContext — execution context passed to each step.
//   - StepResult  — return value from step execution.
//   - StepStatus / RunStatus — string-backed status enums.
//
// The step registry (STEP_REGISTRY in the Python __init__.py) is ported in
// registry.go.
package workflows

// StepStatus is the status of a step execution.
//
// Ported from Python StepStatus(str, Enum): the constants serialize to their
// literal string values ("pending", "running", ...).
type StepStatus string

const (
	StepStatusPending   StepStatus = "pending"
	StepStatusRunning   StepStatus = "running"
	StepStatusCompleted StepStatus = "completed"
	StepStatusFailed    StepStatus = "failed"
	StepStatusSkipped   StepStatus = "skipped"
	StepStatusPaused    StepStatus = "paused"
)

// RunStatus is the status of a workflow run.
//
// Ported from Python RunStatus(str, Enum).
type RunStatus string

const (
	RunStatusCreated   RunStatus = "created"
	RunStatusRunning   RunStatus = "running"
	RunStatusPaused    RunStatus = "paused"
	RunStatusCompleted RunStatus = "completed"
	RunStatusFailed    RunStatus = "failed"
	RunStatusAborted   RunStatus = "aborted"
)

// StepContext is the execution context passed to each step.
//
// It contains everything the step needs to resolve expressions, dispatch
// commands, and record results. Ported from the Python StepContext dataclass;
// mutable-default fields (dict/list) are initialized by NewStepContext so that
// steps writing into the maps do not hit a nil map (Python uses
// field(default_factory=dict)).
type StepContext struct {
	// Inputs holds the resolved workflow inputs (from user prompts / defaults).
	Inputs map[string]any

	// Steps holds accumulated step results keyed by step ID. Each entry is the
	// dict the engine persists per step:
	//   {"type": ..., "integration": ..., "model": ..., "options": ...,
	//    "input": ..., "output": ..., "status": ...}
	Steps map[string]map[string]any

	// Item is the current fan-out item (set only inside fan-out iterations).
	Item any

	// FanIn holds fan-in aggregated results (set only for fan-in steps).
	FanIn map[string]any

	// DefaultIntegration is the workflow-level default integration key.
	DefaultIntegration string

	// DefaultModel is the workflow-level default model.
	DefaultModel string

	// DefaultOptions holds the workflow-level default options.
	DefaultOptions map[string]any

	// ProjectRoot is the project root path.
	ProjectRoot string

	// RunID is the current run ID.
	RunID string
}

// NewStepContext returns a StepContext with its mutable-default fields
// initialized to empty (non-nil) maps, mirroring Python's
// field(default_factory=dict) defaults.
func NewStepContext() *StepContext {
	return &StepContext{
		Inputs:         map[string]any{},
		Steps:          map[string]map[string]any{},
		FanIn:          map[string]any{},
		DefaultOptions: map[string]any{},
	}
}

// StepResult is the return value from a step execution.
//
// Ported from the Python StepResult dataclass. Note the two distinct failure
// channels preserved from Python: Error (string) is the graceful "step ran and
// decided it failed" signal used together with Status == StepStatusFailed,
// while the Go error returned from StepBase.Execute mirrors a Python raise
// (unexpected failure).
type StepResult struct {
	// Status is the step status. Defaults to StepStatusCompleted via
	// NewStepResult (Python default: StepStatus.COMPLETED).
	Status StepStatus

	// Output is the output data (stored as steps.<id>.output).
	Output map[string]any

	// NextSteps holds nested steps to execute (for control-flow steps like
	// if/then).
	NextSteps []map[string]any

	// Error is the error message if the step failed (empty string ~ Python None).
	Error string
}

// NewStepResult returns a StepResult with Python's dataclass defaults: a
// COMPLETED status and empty (non-nil) Output/NextSteps. A step that only sets
// Output is therefore COMPLETED for free, matching Python's
// field(default_factory=...) behavior.
func NewStepResult() StepResult {
	return StepResult{
		Status:    StepStatusCompleted,
		Output:    map[string]any{},
		NextSteps: []map[string]any{},
	}
}

// StepBase is the contract every workflow step type — built-in or
// extension-provided — implements and registers in the step registry.
//
// Thread-safety: the registry hands out step instances that a concurrent
// fan-out (max_concurrency > 1) can invoke Execute on from several goroutines
// at once. Implementations must be stateless / thread-safe — derive all
// per-run state from the config and ctx arguments and never mutate the
// receiver in Execute.
//
// Ported from the Python StepBase ABC. The embeddable BaseStep provides the
// default Validate and CanResume implementations; each concrete step supplies
// TypeKey and Execute.
type StepBase interface {
	// TypeKey matches the type: value in workflow YAML (Python: class
	// attribute type_key).
	TypeKey() string

	// Execute runs the step with the given config (the step configuration from
	// workflow YAML) and ctx (the execution context with inputs, accumulated
	// step results, etc.). It returns a StepResult with status, output data,
	// and optional nested steps. A returned error corresponds to a Python
	// raise (unexpected failure).
	Execute(config map[string]any, ctx *StepContext) (StepResult, error)

	// Validate checks the step configuration and returns a list of error
	// messages. An empty (or nil) slice means the configuration is valid.
	Validate(config map[string]any) []string

	// CanResume reports whether this step can be resumed from the given state.
	CanResume(state map[string]any) bool
}

// BaseStep provides the default Validate and CanResume implementations shared
// by every step type. Concrete steps embed BaseStep and supply their own
// TypeKey and Execute methods; BaseStep deliberately does not implement those,
// so a step that forgets them will not satisfy StepBase.
//
// Ported from the concrete (non-abstract) methods on the Python StepBase ABC.
type BaseStep struct{}

// Validate returns the default step-configuration errors: it requires an "id"
// field. Mirrors Python StepBase.validate.
func (BaseStep) Validate(config map[string]any) []string {
	var errors []string
	if _, ok := config["id"]; !ok {
		errors = append(errors, "Step is missing required 'id' field.")
	}
	return errors
}

// CanResume reports whether this step can be resumed from the given state. The
// default always returns true. Mirrors Python StepBase.can_resume.
func (BaseStep) CanResume(state map[string]any) bool {
	return true
}
