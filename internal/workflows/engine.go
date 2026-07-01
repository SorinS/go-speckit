// Workflow engine — loads, validates, and executes workflow YAML definitions.
//
// Faithful Go port of src/specify_cli/workflows/engine.py from the Python
// spec-kit CLI. The engine is the orchestrator that:
//   - Parses workflow YAML definitions (WorkflowDefinition).
//   - Validates step configurations and requirements (ValidateWorkflow).
//   - Executes steps sequentially, dispatching to the correct step type via the
//     step registry (GetStep) — the engine never imports the steps package, so
//     the registry (registry.go) is the sole coupling point, avoiding the
//     steps↔workflows import cycle.
//   - Manages run-state persistence for resume capability (RunState).
//   - Handles control flow (branching, loops, fan-out/fan-in).
//
// Python raises two distinct failure kinds that the CLI (commands.go)
// discriminates: a ValueError analog (WorkflowValueError, matched via
// errors.As) for authoring/input errors surfaced as "Error: <msg>", and any
// other error (a step's genuine failure) surfaced as "Workflow failed: <msg>".
// FileNotFoundError maps to an error satisfying errors.Is(err, fs.ErrNotExist).
package workflows

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	istate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/sorins/go-speckit/internal/workflows/expressions"
	"gopkg.in/yaml.v3"
)

// WorkflowValueError is the engine's analog of a Python ValueError raised by
// LoadWorkflow / Execute / Resume / input coercion (invalid workflow YAML shape,
// bad input coercion, un-resumable status, malformed run_id, …). commands.go's
// isValueError uses errors.As to distinguish a graceful "Error: <msg>" from an
// unexpected "Workflow failed: <msg>".
type WorkflowValueError struct{ Message string }

func (e *WorkflowValueError) Error() string { return e.Message }

// verr builds a *WorkflowValueError from a printf-style message, mirroring a
// Python `raise ValueError(msg)`.
func verr(format string, args ...any) error {
	return &WorkflowValueError{Message: fmt.Sprintf(format, args...)}
}

// -- Workflow Definition --------------------------------------------------

// WorkflowDefinition is a parsed workflow YAML definition. Ported from the
// Python WorkflowDefinition class. Fields consumed by commands.go are exported;
// the raw parse tree (data / rootNode / stepsRaw) backs validation and the
// resume workflow.yml copy.
type WorkflowDefinition struct {
	data       map[string]any
	rootNode   *yaml.Node // document node, re-marshaled for the resume copy
	sourcePath string

	ID          string
	Name        string
	Version     string
	Author      string
	Description string

	// SchemaVersion holds the raw parsed schema_version (default "1.0"). It is
	// typed any because YAML `schema_version: 1.0` parses as a float, and
	// validation must reject anything that is not the string "1.0"/"1".
	SchemaVersion any

	// DefaultIntegration/DefaultModel are the workflow-level defaults; empty
	// string represents Python's None (no default declared).
	DefaultIntegration string
	DefaultModel       string
	DefaultOptions     map[string]any

	// Requires holds the raw parsed `requires` value (may be a non-mapping
	// before validation, mirroring Python's typed-Any field).
	Requires any

	// Inputs maps input name -> definition; InputsOrder preserves the YAML
	// declaration order that a Go map loses (Python dict order).
	Inputs      map[string]any
	InputsOrder []string

	// Steps is the list of step configs (all-mapping happy path used by
	// execute and commands.go); stepsRaw is the raw parsed value used by
	// validation so non-mapping entries can be reported.
	Steps    []map[string]any
	stepsRaw any
}

// WorkflowDefinitionFromYAML loads and parses a workflow definition from a YAML
// file. Mirrors WorkflowDefinition.from_yaml: a YAML parse error propagates
// as-is (Python's uncaught YAMLError), while a non-mapping document raises the
// ValueError analog.
func WorkflowDefinitionFromYAML(path string) (*WorkflowDefinition, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return workflowDefinitionFromBytes(content, path)
}

func workflowDefinitionFromBytes(content []byte, sourcePath string) (*WorkflowDefinition, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		// Mirror Python's uncaught yaml.YAMLError (not a ValueError).
		return nil, err
	}

	var raw any
	if doc.Kind != 0 {
		if err := doc.Decode(&raw); err != nil {
			return nil, err
		}
	}

	data, ok := raw.(map[string]any)
	if !ok {
		return nil, verr("Workflow YAML must be a mapping, got %s.", pyTypeName(raw))
	}

	def := &WorkflowDefinition{
		data:       data,
		rootNode:   &doc,
		sourcePath: sourcePath,
	}

	workflow, _ := asStringMap(data["workflow"])
	if workflow == nil {
		workflow = map[string]any{}
	}
	def.ID = wfStr(workflow, "id", "")
	def.Name = wfStr(workflow, "name", "")
	def.Version = wfStr(workflow, "version", "0.0.0")
	def.Author = wfStr(workflow, "author", "")
	def.Description = wfStr(workflow, "description", "")

	if v, ok := data["schema_version"]; ok {
		def.SchemaVersion = v
	} else {
		def.SchemaVersion = "1.0"
	}

	def.DefaultIntegration = wfStr(workflow, "integration", "")
	def.DefaultModel = wfStr(workflow, "model", "")
	if opts, ok := asStringMap(workflow["options"]); ok {
		def.DefaultOptions = opts
	} else {
		def.DefaultOptions = map[string]any{}
	}

	if v, ok := data["requires"]; ok {
		def.Requires = v
	} else {
		def.Requires = map[string]any{}
	}

	if inputs, ok := asStringMap(data["inputs"]); ok {
		def.Inputs = inputs
	} else {
		def.Inputs = map[string]any{}
	}
	def.InputsOrder = orderedMapKeys(&doc, "inputs")

	if v, ok := data["steps"]; ok {
		def.stepsRaw = v
	} else {
		def.stepsRaw = []any{}
	}
	if list, ok := def.stepsRaw.([]any); ok {
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				def.Steps = append(def.Steps, m)
			}
		}
	}

	return def, nil
}

// wfStr returns m[key] coerced to a string, or def when key is absent or its
// value is null. A present, non-null, non-string value is coerced via Python
// str() (pyStr) so authoring mistakes surface at validation time rather than as
// a crash; a null value is treated like a missing key so the truthiness checks
// in ValidateWorkflow (`if not definition.id`) still fire.
func wfStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok && v != nil {
		return pyStr(v)
	}
	return def
}

// orderedMapKeys extracts the declaration order of the mapping stored under
// topKey in the parsed document node, since decoding YAML into a Go map loses
// key order (Python dicts preserve it).
func orderedMapKeys(doc *yaml.Node, topKey string) []string {
	if doc == nil || len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == topKey {
			val := root.Content[i+1]
			if val.Kind != yaml.MappingNode {
				return nil
			}
			keys := make([]string, 0, len(val.Content)/2)
			for j := 0; j+1 < len(val.Content); j += 2 {
				keys = append(keys, val.Content[j].Value)
			}
			return keys
		}
	}
	return nil
}

// -- Workflow Validation --------------------------------------------------

// idPattern matches a workflow ID: lowercase alphanumeric with hyphens.
var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$|^[a-z0-9]$`)

// semverPattern matches an X.Y.Z semantic version.
var semverPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// recognizedRequiresKeys is the fixed set of keys accepted under a workflow's
// `requires` block (advisory pre-conditions). Ported from
// _RECOGNIZED_REQUIRES_KEYS.
var recognizedRequiresKeys = map[string]bool{"speckit_version": true, "integrations": true}

// validStepTypes returns the set of valid step types from the registry, with
// the hardcoded built-in fallback used when the registry is empty (e.g. an
// isolated `go test` of this package that does not link the steps package).
// Ports _get_valid_step_types.
func validStepTypes() map[string]bool {
	kinds := RegisteredStepKinds()
	if len(kinds) > 0 {
		set := make(map[string]bool, len(kinds))
		for _, k := range kinds {
			set[k] = true
		}
		return set
	}
	return map[string]bool{
		"command": true, "shell": true, "prompt": true, "gate": true,
		"if": true, "init": true, "switch": true, "while": true,
		"do-while": true, "fan-out": true, "fan-in": true,
	}
}

// ValidateWorkflow validates a workflow definition and returns error messages;
// an empty slice means valid. Ports validate_workflow.
func ValidateWorkflow(definition *WorkflowDefinition) []string {
	var errs []string

	// Schema version.
	sv, isStr := definition.SchemaVersion.(string)
	if !(isStr && (sv == "1.0" || sv == "1")) {
		errs = append(errs, fmt.Sprintf("Unsupported schema_version %s. Expected '1.0'.", pyRepr(definition.SchemaVersion)))
	}

	// Top-level fields.
	if definition.ID == "" {
		errs = append(errs, "Workflow is missing 'workflow.id'.")
	} else if !idPattern.MatchString(definition.ID) {
		errs = append(errs, fmt.Sprintf("Workflow ID %s must be lowercase alphanumeric with hyphens.", pyRepr(definition.ID)))
	}

	if definition.Name == "" {
		errs = append(errs, "Workflow is missing 'workflow.name'.")
	}

	if definition.Version == "" {
		errs = append(errs, "Workflow is missing 'workflow.version'.")
	} else if !semverPattern.MatchString(definition.Version) {
		errs = append(errs, fmt.Sprintf("Workflow version %s is not valid semantic versioning (expected X.Y.Z).", pyRepr(definition.Version)))
	}

	// Inputs.
	if inputs, ok := asStringMap(definition.data["inputs"]); ok || definition.data["inputs"] == nil {
		if definition.data["inputs"] != nil && !ok {
			errs = append(errs, "'inputs' must be a mapping (or omitted).")
		} else {
			for _, name := range definition.InputsOrder {
				inputDef, ok := inputs[name].(map[string]any)
				if !ok {
					errs = append(errs, fmt.Sprintf("Input %s must be a mapping.", pyRepr(name)))
					continue
				}
				if it, ok := inputDef["type"]; ok && pyBool(it) {
					if s, ok := it.(string); !ok || (s != "string" && s != "number" && s != "boolean") {
						errs = append(errs, fmt.Sprintf("Input %s has invalid type %s. Must be 'string', 'number', or 'boolean'.", pyRepr(name), pyRepr(it)))
					}
				}
				if dv, has := inputDef["default"]; has {
					isAutoIntegration := name == "integration" && dv == "auto"
					valDef := inputDef
					if isAutoIntegration {
						if _, hasEnum := inputDef["enum"]; hasEnum {
							valDef = mapWithout(inputDef, "enum")
						}
					}
					if _, err := coerceInput(name, dv, valDef); err != nil {
						errs = append(errs, fmt.Sprintf("Input %s has invalid default: %s", pyRepr(name), coerceErrMsg(err)))
					}
				}
			}
		}
	} else {
		errs = append(errs, "'inputs' must be a mapping (or omitted).")
	}

	// Requires.
	if reqMap, ok := asStringMap(definition.Requires); ok {
		keys := make([]string, 0, len(reqMap))
		for k := range reqMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if key == "permissions" {
				errs = append(errs, "'requires.permissions' is not a recognized or enforced capability gate — shell steps always run with the user's privileges. Remove it and gate sensitive steps with a 'gate' step instead.")
			} else if !recognizedRequiresKeys[key] {
				errs = append(errs, fmt.Sprintf("Unknown 'requires' key %s. Recognized keys: %s.", pyRepr(key), strings.Join(sortedRecognizedRequiresKeys(), ", ")))
			}
		}
	} else {
		errs = append(errs, "'requires' must be a mapping (or omitted).")
	}

	// Steps.
	stepsList, isList := definition.stepsRaw.([]any)
	if !isList {
		errs = append(errs, "'steps' must be a list.")
		return errs
	}
	if len(stepsList) == 0 {
		errs = append(errs, "Workflow has no steps defined.")
	}

	seenIDs := map[string]bool{}
	validateStepsRaw(stepsList, seenIDs, &errs)

	return errs
}

func sortedRecognizedRequiresKeys() []string {
	keys := make([]string, 0, len(recognizedRequiresKeys))
	for k := range recognizedRequiresKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// coerceErrMsg returns the message from a coerceInput error (the *WorkflowValueError
// text or a generic error string).
func coerceErrMsg(err error) string {
	var ve *WorkflowValueError
	if errors.As(err, &ve) {
		return ve.Message
	}
	return err.Error()
}

// validateStepsRaw recursively validates a list of steps. Ports _validate_steps.
func validateStepsRaw(steps []any, seenIDs map[string]bool, errs *[]string) {
	valid := validStepTypes()
	for _, sc := range steps {
		stepConfig, ok := sc.(map[string]any)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("Step must be a mapping, got %s.", pyTypeName(sc)))
			continue
		}

		stepIDVal, hasID := stepConfig["id"]
		if !hasID || !pyBool(stepIDVal) {
			*errs = append(*errs, "Step is missing 'id' field.")
			continue
		}
		stepID := pyStr(stepIDVal)

		if strings.Contains(stepID, ":") {
			*errs = append(*errs, fmt.Sprintf("Step ID %s contains ':' which is reserved for engine-generated nested IDs (parentId:childId).", pyRepr(stepIDVal)))
		}

		if seenIDs[stepID] {
			*errs = append(*errs, fmt.Sprintf("Duplicate step ID %s.", pyRepr(stepIDVal)))
		}
		seenIDs[stepID] = true

		var stepType any = "command"
		if v, ok := stepConfig["type"]; ok {
			stepType = v
		}
		stepTypeStr, _ := stepType.(string)
		if !valid[stepTypeStr] {
			*errs = append(*errs, fmt.Sprintf("Step %s has invalid type %s.", pyRepr(stepIDVal), pyRepr(stepType)))
			continue
		}

		if impl := GetStep(stepTypeStr); impl != nil {
			*errs = append(*errs, impl.Validate(stepConfig)...)
		}

		if coe, has := stepConfig["continue_on_error"]; has {
			if _, ok := coe.(bool); !ok {
				*errs = append(*errs, fmt.Sprintf("Step %s: 'continue_on_error' must be a boolean, got %s.", pyRepr(stepIDVal), pyTypeName(coe)))
			}
		}

		if stepTypeStr == "fan-in" {
			if waitFor, ok := stepConfig["wait_for"].([]any); ok {
				for _, w := range waitFor {
					wid, isStr := w.(string)
					if !isStr {
						*errs = append(*errs, fmt.Sprintf("Fan-in step %s: 'wait_for' entries must be step-id strings, got %s (%s).", pyRepr(stepIDVal), pyTypeName(w), pyRepr(w)))
					} else if wid == stepID {
						*errs = append(*errs, fmt.Sprintf("Fan-in step %s: 'wait_for' references itself; a fan-in cannot wait for its own results.", pyRepr(stepIDVal)))
					} else if !seenIDs[wid] {
						*errs = append(*errs, fmt.Sprintf("Fan-in step %s: 'wait_for' references unknown or not-yet-declared step id %s.", pyRepr(stepIDVal), pyRepr(w)))
					}
				}
			}
		}

		for _, nestedKey := range []string{"then", "else", "steps"} {
			if nested, ok := stepConfig[nestedKey].([]any); ok {
				validateStepsRaw(nested, seenIDs, errs)
			}
		}

		if cases, ok := asStringMap(stepConfig["cases"]); ok {
			caseKeys := make([]string, 0, len(cases))
			for k := range cases {
				caseKeys = append(caseKeys, k)
			}
			sort.Strings(caseKeys)
			for _, k := range caseKeys {
				if caseSteps, ok := cases[k].([]any); ok {
					validateStepsRaw(caseSteps, seenIDs, errs)
				}
			}
		}

		if def, ok := stepConfig["default"].([]any); ok {
			validateStepsRaw(def, seenIDs, errs)
		}

		if fanStep, ok := asStringMap(stepConfig["step"]); ok {
			var fanErrs []string
			validateStepsRaw([]any{fanStep}, map[string]bool{}, &fanErrs)
			*errs = append(*errs, fanErrs...)
		}
	}
}

// -- Run State Persistence ------------------------------------------------

// runIDPattern constrains a run_id to a safe path component: alphanumeric with
// hyphens/underscores, starting with an alphanumeric. Ports _RUN_ID_PATTERN.
var runIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// validateRunID returns a ValueError analog if run_id is not a safe path
// component. This is the single source of truth for a valid run_id; it is
// called before any path interpolation so a traversal value cannot escape the
// runs directory. Ports RunState._validate_run_id.
func validateRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return verr("Invalid run_id %s: must be alphanumeric with hyphens/underscores only (and must start with an alphanumeric character).", pyRepr(runID))
	}
	return nil
}

// RunState manages workflow run state for persistence and resume. Ported from
// the Python RunState class.
type RunState struct {
	RunID            string
	WorkflowID       string
	Status           RunStatus
	CurrentStepIndex int
	CurrentStepID    string
	StepResults      map[string]map[string]any
	// StepOrder preserves the insertion order of StepResults keys (Python dict
	// order), so `workflow status` renders steps deterministically.
	StepOrder  []string
	Inputs     map[string]any
	CreatedAt  string
	UpdatedAt  string
	LogEntries []map[string]any

	projectRoot string
	// mu guards StepResults/StepOrder mutation and save() so a concurrent
	// fan-out cannot mutate the map while save() serializes it.
	mu sync.Mutex
	// logMu serializes append_log's list append + log.jsonl write.
	logMu sync.Mutex
}

// newRunState builds a RunState. When autoGenerate is true the run_id is
// generated (Python's run_id=None path); otherwise runID is used verbatim. The
// resulting id is always validated (rejecting an explicit empty/malformed id).
// Ports RunState.__init__.
func newRunState(runID, workflowID, projectRoot string, autoGenerate bool) (*RunState, error) {
	id := runID
	if autoGenerate {
		id = genRunID()
	}
	if err := validateRunID(id); err != nil {
		return nil, err
	}
	root := projectRoot
	if root == "" {
		root = "."
	}
	now := isoformatUTC(time.Now())
	return &RunState{
		RunID:            id,
		WorkflowID:       workflowID,
		Status:           RunStatusCreated,
		CurrentStepIndex: 0,
		StepResults:      map[string]map[string]any{},
		Inputs:           map[string]any{},
		CreatedAt:        now,
		UpdatedAt:        now,
		projectRoot:      root,
	}, nil
}

// genRunID returns an 8-hex-char run id, matching the shape of Python's
// str(uuid.uuid4())[:8] (4 random bytes, hex-encoded).
func genRunID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *RunState) runsDir() string {
	return filepath.Join(s.projectRoot, ".specify", "workflows", "runs", s.RunID)
}

// recordStepResult records one step's result under the run lock, appending to
// StepOrder only when the key is new. Ports RunState.record_step_result plus the
// insertion-order tracking a Go map cannot provide natively.
func (s *RunState) recordStepResult(stepID string, data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.StepResults[stepID]; !exists {
		s.StepOrder = append(s.StepOrder, stepID)
	}
	s.StepResults[stepID] = data
}

// setStepOutput replaces an already-recorded step's output under the run lock.
// Ports RunState.set_step_output.
func (s *RunState) setStepOutput(stepID string, output any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.StepResults[stepID]; ok {
		d["output"] = output
	}
}

// save persists current state to disk under the run lock, writing each file
// atomically (temp file + rename). Ports RunState.save.
func (s *RunState) save() error {
	dir := s.runsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.UpdatedAt = isoformatUTC(time.Now())

	stateData := newOrderedObject()
	stateData.Set("run_id", s.RunID)
	stateData.Set("workflow_id", s.WorkflowID)
	stateData.Set("status", string(s.Status))
	stateData.Set("current_step_index", s.CurrentStepIndex)
	stateData.Set("current_step_id", nilIfEmpty(s.CurrentStepID))
	stepResults := newOrderedObject()
	for _, sid := range s.StepOrder {
		stepResults.Set(sid, s.StepResults[sid])
	}
	stateData.Set("step_results", stepResults)
	stateData.Set("created_at", s.CreatedAt)
	stateData.Set("updated_at", s.UpdatedAt)

	if err := atomicWriteJSON(filepath.Join(dir, "state.json"), stateData); err != nil {
		return err
	}
	inputsData := newOrderedObject()
	inputsData.Set("inputs", mapToOrdered(s.Inputs))
	return atomicWriteJSON(filepath.Join(dir, "inputs.json"), inputsData)
}

// atomicWriteJSON writes data as indented (indent=2) JSON to path atomically.
// Ports RunState._atomic_write_json.
func atomicWriteJSON(path string, data any) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(pyDump(data, 2)); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// LoadRunState loads a run state from disk. It validates run_id before building
// the lookup path (traversal guard) and returns an error satisfying
// errors.Is(err, fs.ErrNotExist) when the state file is absent. Ports
// RunState.load.
func LoadRunState(runID, projectRoot string) (*RunState, error) {
	if err := validateRunID(runID); err != nil {
		return nil, err
	}
	root := projectRoot
	if root == "" {
		root = "."
	}
	runsDir := filepath.Join(root, ".specify", "workflows", "runs", runID)
	statePath := filepath.Join(runsDir, "state.json")
	if !pathExists(statePath) {
		return nil, fmt.Errorf("Run state not found: %s: %w", statePath, fs.ErrNotExist)
	}

	content, err := os.ReadFile(statePath)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeOrdered(content)
	if err != nil {
		return nil, err
	}
	obj, ok := decoded.(*orderedObject)
	if !ok {
		return nil, fmt.Errorf("Run state not found: %s: %w", statePath, fs.ErrNotExist)
	}

	state, err := newRunState(orderedGetStr(obj, "run_id"), orderedGetStr(obj, "workflow_id"), root, false)
	if err != nil {
		return nil, err
	}
	state.Status = RunStatus(orderedGetStr(obj, "status"))
	if v, ok := obj.Get("current_step_index"); ok {
		if n, ok := pyInt(v); ok {
			state.CurrentStepIndex = n
		}
	}
	if v, ok := obj.Get("current_step_id"); ok && v != nil {
		state.CurrentStepID = pyStr(v)
	}
	if sr, ok := obj.Get("step_results"); ok {
		if srObj, ok := sr.(*orderedObject); ok {
			for _, sid := range srObj.Keys() {
				val, _ := srObj.Get(sid)
				m, _ := orderedToGo(val).(map[string]any)
				if m == nil {
					m = map[string]any{}
				}
				state.StepResults[sid] = m
				state.StepOrder = append(state.StepOrder, sid)
			}
		}
	}
	state.CreatedAt = orderedGetStr(obj, "created_at")
	state.UpdatedAt = orderedGetStr(obj, "updated_at")

	inputsPath := filepath.Join(runsDir, "inputs.json")
	if pathExists(inputsPath) {
		if ic, err := os.ReadFile(inputsPath); err == nil {
			if idec, err := decodeOrdered(ic); err == nil {
				if iobj, ok := idec.(*orderedObject); ok {
					if inp, ok := iobj.Get("inputs"); ok {
						if m, ok := orderedToGo(inp).(map[string]any); ok {
							state.Inputs = m
						}
					}
				}
			}
		}
	}

	return state, nil
}

// appendLog appends a log entry to the run log under the log lock. Ports
// RunState.append_log.
func (s *RunState) appendLog(entry map[string]any) {
	entry["timestamp"] = isoformatUTC(time.Now())
	dir := s.runsDir()
	_ = os.MkdirAll(dir, 0o755)
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.LogEntries = append(s.LogEntries, entry)
	f, err := os.OpenFile(filepath.Join(dir, "log.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(pyDump(entry, 0), '\n'))
}

// -- Workflow Engine ------------------------------------------------------

// WorkflowEngine orchestrates loading, validating, and executing workflow
// definitions. Ported from the Python WorkflowEngine class.
type WorkflowEngine struct {
	ProjectRoot string
	// OnStepStart, when set, is invoked as each step begins (the CLI wires a
	// console.print lambda). Serialized so a concurrent fan-out cannot
	// interleave the callback's output.
	OnStepStart func(stepID, label string)

	callbackMu sync.Mutex
}

// NewWorkflowEngine returns an engine rooted at projectRoot. Ports
// WorkflowEngine.__init__.
func NewWorkflowEngine(projectRoot string) *WorkflowEngine {
	root := projectRoot
	if root == "" {
		root = "."
	}
	return &WorkflowEngine{ProjectRoot: root}
}

// LoadWorkflow loads a workflow from an installed ID or a local YAML path.
// Returns an error satisfying errors.Is(err, fs.ErrNotExist) when the workflow
// cannot be found. Ports WorkflowEngine.load_workflow.
func (e *WorkflowEngine) LoadWorkflow(source string) (*WorkflowDefinition, error) {
	path := expandUser(source)
	ext := strings.ToLower(filepath.Ext(path))
	if (ext == ".yml" || ext == ".yaml") && isRegularFile(path) {
		return WorkflowDefinitionFromYAML(path)
	}

	installedPath := filepath.Join(e.ProjectRoot, ".specify", "workflows", source, "workflow.yml")
	if pathExists(installedPath) {
		return WorkflowDefinitionFromYAML(installedPath)
	}

	return nil, fmt.Errorf("Workflow not found: %s: %w", source, fs.ErrNotExist)
}

// Validate validates a workflow definition. Ports WorkflowEngine.validate.
func (e *WorkflowEngine) Validate(definition *WorkflowDefinition) []string {
	return ValidateWorkflow(definition)
}

// Execute runs a workflow definition and returns the final RunState after
// execution completes (or pauses). Ports WorkflowEngine.execute.
func (e *WorkflowEngine) Execute(definition *WorkflowDefinition, inputs map[string]any) (*RunState, error) {
	autoGenerate := true
	runID := ""
	if env := strings.TrimSpace(os.Getenv("SPECKIT_WORKFLOW_RUN_ID")); env != "" {
		runID = env
		autoGenerate = false
	}

	state, err := newRunState(runID, definition.ID, e.ProjectRoot, autoGenerate)
	if err != nil {
		return nil, err
	}

	// Persist a copy of the workflow definition so resume can reload it even if
	// the original source is no longer available.
	runDir := filepath.Join(e.ProjectRoot, ".specify", "workflows", "runs", state.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}
	if err := e.writeWorkflowCopy(definition, filepath.Join(runDir, "workflow.yml")); err != nil {
		return nil, err
	}

	// Resolve inputs (a ValueError analog here propagates without marking the
	// run FAILED, mirroring Python's ordering: _resolve_inputs runs before the
	// step-execution try block).
	resolvedInputs, err := e.resolveInputs(definition, inputs)
	if err != nil {
		return nil, err
	}
	state.Inputs = resolvedInputs
	state.Status = RunStatusRunning
	if err := state.save(); err != nil {
		return nil, err
	}

	context := &StepContext{
		Inputs:             resolvedInputs,
		Steps:              map[string]map[string]any{},
		FanIn:              map[string]any{},
		DefaultIntegration: definition.DefaultIntegration,
		DefaultModel:       definition.DefaultModel,
		DefaultOptions:     definition.DefaultOptions,
		ProjectRoot:        e.ProjectRoot,
		RunID:              state.RunID,
	}

	if execErr := e.executeSteps(definition.Steps, context, state, 0); execErr != nil {
		state.Status = RunStatusFailed
		state.appendLog(map[string]any{"event": "workflow_failed", "error": execErr.Error()})
		_ = state.save()
		return nil, execErr
	}

	if state.Status == RunStatusRunning {
		state.Status = RunStatusCompleted
	}
	state.appendLog(map[string]any{"event": "workflow_finished", "status": string(state.Status)})
	_ = state.save()
	return state, nil
}

// Resume resumes a paused or failed run. Newly-supplied inputs are merged over
// the persisted inputs and re-resolved. Ports WorkflowEngine.resume.
func (e *WorkflowEngine) Resume(runID string, inputs map[string]any) (*RunState, error) {
	state, err := LoadRunState(runID, e.ProjectRoot)
	if err != nil {
		return nil, err
	}
	if state.Status != RunStatusPaused && state.Status != RunStatusFailed {
		return nil, verr("Cannot resume run %s with status %s.", pyRepr(runID), pyRepr(string(state.Status)))
	}

	// Prefer the persisted run copy so resume works even if the original source
	// is gone.
	runDir := filepath.Join(e.ProjectRoot, ".specify", "workflows", "runs", runID)
	runCopy := filepath.Join(runDir, "workflow.yml")
	var definition *WorkflowDefinition
	if pathExists(runCopy) {
		definition, err = WorkflowDefinitionFromYAML(runCopy)
	} else {
		definition, err = e.LoadWorkflow(state.WorkflowID)
	}
	if err != nil {
		return nil, err
	}

	if len(inputs) > 0 {
		merged := map[string]any{}
		for k, v := range state.Inputs {
			merged[k] = v
		}
		for k, v := range inputs {
			merged[k] = v
		}
		resolved, err := e.resolveInputs(definition, merged)
		if err != nil {
			return nil, err
		}
		state.Inputs = resolved
	}

	context := &StepContext{
		Inputs:             state.Inputs,
		Steps:              state.StepResults, // aliased: recordResult writes only through the run lock
		FanIn:              map[string]any{},
		DefaultIntegration: definition.DefaultIntegration,
		DefaultModel:       definition.DefaultModel,
		DefaultOptions:     definition.DefaultOptions,
		ProjectRoot:        e.ProjectRoot,
		RunID:              state.RunID,
	}

	state.Status = RunStatusRunning
	if err := state.save(); err != nil {
		return nil, err
	}

	remaining := definition.Steps
	if state.CurrentStepIndex >= 0 && state.CurrentStepIndex <= len(definition.Steps) {
		remaining = definition.Steps[state.CurrentStepIndex:]
	}
	stepOffset := state.CurrentStepIndex

	if execErr := e.executeSteps(remaining, context, state, stepOffset); execErr != nil {
		state.Status = RunStatusFailed
		state.appendLog(map[string]any{"event": "resume_failed", "error": execErr.Error()})
		_ = state.save()
		return nil, execErr
	}

	if state.Status == RunStatusRunning {
		state.Status = RunStatusCompleted
	}
	state.appendLog(map[string]any{"event": "workflow_finished", "status": string(state.Status)})
	_ = state.save()
	return state, nil
}

// writeWorkflowCopy persists the workflow YAML to dst, re-marshaling the parsed
// document node so key order is preserved (Python's yaml.safe_dump(..., sort_keys=False)).
func (e *WorkflowEngine) writeWorkflowCopy(definition *WorkflowDefinition, dst string) error {
	var out []byte
	var err error
	if definition.rootNode != nil {
		out, err = yaml.Marshal(definition.rootNode)
	} else {
		out, err = yaml.Marshal(definition.data)
	}
	if err != nil {
		return err
	}
	return os.WriteFile(dst, out, 0o644)
}

// recordResult records a step result into both the live context and persistent
// state. On a resume run context.Steps IS state.StepResults, so the locked write
// suffices; mirror into context.Steps separately only when it is a distinct
// object (a fresh run). Ports WorkflowEngine._record_result.
func (e *WorkflowEngine) recordResult(context *StepContext, state *RunState, stepID string, data map[string]any) {
	if !sameStepsMap(context.Steps, state.StepResults) {
		context.Steps[stepID] = data
	}
	state.recordStepResult(stepID, data)
}

// halting reports whether a run status is a terminal/paused halt.
func halting(s RunStatus) bool {
	return s == RunStatusPaused || s == RunStatusFailed || s == RunStatusAborted
}

// executeSteps executes a list of steps sequentially. A non-nil error mirrors a
// Python raise (unexpected step failure) that marks the run FAILED at the top
// level; a graceful StepStatus.FAILED is handled inline. Ports
// WorkflowEngine._execute_steps.
func (e *WorkflowEngine) executeSteps(steps []map[string]any, context *StepContext, state *RunState, stepOffset int) error {
	for i, stepConfig := range steps {
		stepID := fmt.Sprintf("step-%d", i)
		if v, ok := stepConfig["id"]; ok {
			stepID = pyStr(v)
		}
		var stepType any = "command"
		if v, ok := stepConfig["type"]; ok {
			stepType = v
		}
		stepTypeStr, _ := stepType.(string)

		state.CurrentStepID = stepID
		if stepOffset >= 0 {
			state.CurrentStepIndex = stepOffset + i
		}
		if err := state.save(); err != nil {
			return err
		}

		state.appendLog(map[string]any{"event": "step_started", "step_id": stepID, "type": stepType})

		// Progress label — the step's command or its type.
		labelVal := stepType
		if v, ok := stepConfig["command"]; ok && pyBool(v) {
			labelVal = v
		}
		if e.OnStepStart != nil {
			e.callbackMu.Lock()
			e.OnStepStart(stepID, pyStr(labelVal))
			e.callbackMu.Unlock()
		}

		impl := GetStep(stepTypeStr)
		if impl == nil {
			state.Status = RunStatusFailed
			state.appendLog(map[string]any{
				"event":   "step_failed",
				"step_id": stepID,
				"error":   fmt.Sprintf("Unknown step type: %s", pyRepr(stepType)),
			})
			_ = state.save()
			return nil
		}

		result, err := impl.Execute(stepConfig, context)
		if err != nil {
			return err
		}
		output := result.Output
		if output == nil {
			output = map[string]any{}
		}

		stepData := map[string]any{
			"type":        stepType,
			"integration": engineOr(output["integration"], stepConfig["integration"], emptyToNil(context.DefaultIntegration)),
			"model":       engineOr(output["model"], stepConfig["model"], emptyToNil(context.DefaultModel)),
			"options":     engineOr(output["options"], cfgGet(stepConfig, "options", map[string]any{})),
			"input":       engineOr(output["input"], cfgGet(stepConfig, "input", map[string]any{})),
			"output":      output,
			"status":      string(result.Status),
		}
		e.recordResult(context, state, stepID, stepData)

		state.appendLog(map[string]any{"event": "step_completed", "step_id": stepID, "status": string(result.Status)})

		// Gate pauses.
		if result.Status == StepStatusPaused {
			state.Status = RunStatusPaused
			_ = state.save()
			return nil
		}

		// Failures.
		if result.Status == StepStatusFailed {
			if pyBool(output["aborted"]) {
				state.Status = RunStatusAborted
				state.appendLog(map[string]any{"event": "workflow_aborted", "step_id": stepID})
				_ = state.save()
				return nil
			}

			// continue_on_error: only a literal boolean true routes around the
			// failure (identity comparison, not truthiness).
			if coe, ok := stepConfig["continue_on_error"].(bool); ok && coe {
				state.appendLog(map[string]any{"event": "step_continue_on_error", "step_id": stepID, "error": nilIfEmpty(result.Error)})
				_ = state.save()
				continue
			}

			state.Status = RunStatusFailed
			state.appendLog(map[string]any{"event": "step_failed", "step_id": stepID, "error": nilIfEmpty(result.Error)})
			_ = state.save()
			return nil
		}

		// Nested steps (control flow).
		if len(result.NextSteps) > 0 {
			nextSteps := toStepMaps(result.NextSteps)
			if err := e.executeSteps(nextSteps, context, state, -1); err != nil {
				return err
			}
			if halting(state.Status) {
				return nil
			}

			// Loop iteration: while/do-while re-evaluate after the body.
			if stepType == "while" || stepType == "do-while" {
				maxIters := 10
				if mi, ok := stepConfig["max_iterations"].(int); ok && mi >= 1 {
					maxIters = mi
				}
				var condition any = false
				if c, ok := stepConfig["condition"]; ok {
					condition = c
				}
				for loopIter := 0; loopIter < maxIters-1; loopIter++ {
					ok, err := expressions.EvaluateCondition(condition, context)
					if err != nil {
						return err
					}
					if !ok {
						break
					}
					for nsIdx, ns := range nextSteps {
						nsCopy := shallowCopyMap(ns)
						var orig string
						if v, ok := nsCopy["id"]; ok && pyBool(v) {
							orig = pyStr(v)
						}
						baseID := orig
						if baseID == "" {
							baseID = fmt.Sprintf("step-%d", nsIdx)
						}
						nsCopy["id"] = fmt.Sprintf("%s:%s:%d", stepID, baseID, loopIter+1)
						if err := e.executeSteps([]map[string]any{nsCopy}, context, state, -1); err != nil {
							return err
						}
						if halting(state.Status) {
							return nil
						}
						if orig != "" {
							if rec, ok := context.Steps[nsCopy["id"].(string)]; ok {
								e.recordResult(context, state, orig, rec)
							}
						}
					}
				}
			}
		}

		// Fan-out: execute the nested step template once per item.
		if stepType == "fan-out" {
			items, _ := output["items"].([]any)
			template, _ := asStringMap(output["step_template"])
			if len(template) > 0 && len(items) > 0 {
				fanOutResults, err := e.runFanOut(items, template, stepID, context, state, cfgGet(output, "max_concurrency", 1))
				if err != nil {
					return err
				}
				context.Item = nil
				fanOutOutput := shallowCopyMap(output)
				fanOutOutput["results"] = fanOutResults
				state.setStepOutput(stepID, fanOutOutput)
				if halting(state.Status) {
					return nil
				}
			} else {
				output["results"] = []any{}
				state.setStepOutput(stepID, output)
			}
		}
	}
	return nil
}

// runFanOut runs a fan-out template once per item, returning per-item outputs in
// item order. max_concurrency <= 1 runs sequentially (default); > 1 runs items
// on a bounded sliding window. Ports WorkflowEngine._run_fan_out.
//
// Go note: unlike CPython's GIL, concurrent map writes panic, so each
// concurrent item runs against its own StepContext whose Steps map is a snapshot
// of the shared state; results are read back from that private map and mirrored
// into the shared state only through the run lock. After the pool joins,
// item results are merged into the outer context (single-threaded) so later
// steps observe them exactly as the sequential path leaves them.
func (e *WorkflowEngine) runFanOut(items []any, template map[string]any, stepID string, context *StepContext, state *RunState, maxConcurrency any) ([]any, error) {
	if len(items) == 0 {
		return []any{}, nil
	}

	workers := 1
	if n, ok := pyInt(maxConcurrency); ok && n > 1 {
		workers = n
	}
	if workers > len(items) {
		workers = len(items)
	}

	baseID := "item"
	if v, ok := template["id"]; ok && pyBool(v) {
		baseID = pyStr(v)
	}
	itemID := func(idx int) string { return fmt.Sprintf("%s:%s:%d", stepID, baseID, idx) }

	runItem := func(idx int, itemCtx *StepContext) (any, error) {
		itemStep := shallowCopyMap(template)
		id := itemID(idx)
		itemStep["id"] = id
		if err := e.executeSteps([]map[string]any{itemStep}, itemCtx, state, -1); err != nil {
			return nil, err
		}
		if rec, ok := itemCtx.Steps[id]; ok {
			if out, ok := rec["output"]; ok {
				return out, nil
			}
		}
		return map[string]any{}, nil
	}

	// Sequential path — identical to the historical behavior.
	if workers <= 1 {
		results := make([]any, 0, len(items))
		for idx, itemVal := range items {
			context.Item = itemVal
			out, err := runItem(idx, context)
			if err != nil {
				return nil, err
			}
			results = append(results, out)
			if halting(state.Status) {
				break
			}
		}
		return results, nil
	}

	// Concurrent path — bounded sliding window; results assembled in item order.
	n := len(items)
	slots := make([]any, n)

	runIsolated := func(idx int) (any, error) {
		itemCtx := *context
		itemCtx.Item = items[idx]
		state.mu.Lock()
		snap := make(map[string]map[string]any, len(state.StepResults))
		for k, v := range state.StepResults {
			snap[k] = v
		}
		state.mu.Unlock()
		itemCtx.Steps = snap
		return runItem(idx, &itemCtx)
	}

	itemHaltStatus := func(idx int) (RunStatus, bool) {
		state.mu.Lock()
		rec := state.StepResults[itemID(idx)]
		runStatus := state.Status
		state.mu.Unlock()
		if rec == nil {
			if halting(runStatus) {
				return runStatus, true
			}
			return "", false
		}
		status, _ := rec["status"].(string)
		if status == string(StepStatusPaused) {
			return RunStatusPaused, true
		}
		if status == string(StepStatusFailed) {
			out, _ := rec["output"].(map[string]any)
			if out != nil && pyBool(out["aborted"]) {
				return RunStatusAborted, true
			}
			if coe, ok := template["continue_on_error"].(bool); !ok || !coe {
				return RunStatusFailed, true
			}
		}
		return "", false
	}

	type itemResult struct {
		val any
		err error
	}
	launch := func(idx int) chan itemResult {
		ch := make(chan itemResult, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					ch <- itemResult{err: fmt.Errorf("fan-out item panicked: %v", r)}
				}
			}()
			v, err := runIsolated(idx)
			ch <- itemResult{val: v, err: err}
		}()
		return ch
	}

	futures := map[int]chan itemResult{}
	nextSubmit := 0
	haltIdx := -1
	var haltStatus RunStatus
	collected := 0
	var retErr error

	for idx := 0; idx < n; idx++ {
		for nextSubmit < n && len(futures) < workers && !halting(state.Status) {
			futures[nextSubmit] = launch(nextSubmit)
			nextSubmit++
		}
		ch, ok := futures[idx]
		if !ok {
			break
		}
		delete(futures, idx)
		r := <-ch
		if r.err != nil {
			retErr = r.err
			break
		}
		slots[idx] = r.val
		collected = idx + 1
		if hs, isHalt := itemHaltStatus(idx); isHalt {
			haltIdx = idx
			haltStatus = hs
			break
		}
	}

	// Drain any outstanding futures so no goroutine writes state after we return.
	for _, ch := range futures {
		<-ch
	}

	// Merge item results into the outer context (single-threaded post-join) so
	// later steps see them, matching the sequential path.
	if !sameStepsMap(context.Steps, state.StepResults) {
		state.mu.Lock()
		for idx := 0; idx < n; idx++ {
			if rec, ok := state.StepResults[itemID(idx)]; ok {
				context.Steps[itemID(idx)] = rec
			}
		}
		state.mu.Unlock()
	}

	if retErr != nil {
		return nil, retErr
	}
	if haltIdx >= 0 {
		state.Status = haltStatus
		return slots[:haltIdx+1], nil
	}
	return slots[:collected], nil
}

// resolveInputs resolves workflow inputs against definitions and provided
// values. Ports WorkflowEngine._resolve_inputs.
func (e *WorkflowEngine) resolveInputs(definition *WorkflowDefinition, provided map[string]any) (map[string]any, error) {
	resolved := map[string]any{}
	for _, name := range definition.InputsOrder {
		inputDef, ok := definition.Inputs[name].(map[string]any)
		if !ok {
			continue
		}
		var value any
		if pv, has := provided[name]; has {
			value = e.resolveDefault(name, pv)
		} else if dv, has := inputDef["default"]; has {
			value = e.resolveDefault(name, dv)
		} else if pyBool(inputDef["required"]) {
			return nil, verr("Required input %s not provided.", pyRepr(name))
		} else {
			continue
		}

		coerceDef := inputDef
		if name == "integration" && value == "auto" {
			if _, hasEnum := inputDef["enum"]; hasEnum {
				coerceDef = mapWithout(inputDef, "enum")
			}
		}
		cv, err := coerceInput(name, value, coerceDef)
		if err != nil {
			return nil, err
		}
		resolved[name] = cv
	}
	return resolved, nil
}

// resolveDefault resolves special default sentinels against project state.
// Ports WorkflowEngine._resolve_default.
func (e *WorkflowEngine) resolveDefault(name string, def any) any {
	if name == "integration" && def == "auto" {
		if resolved := e.loadProjectIntegration(); resolved != nil {
			return *resolved
		}
	}
	return def
}

// loadProjectIntegration reads the default integration key from
// .specify/integration.json, delegating to the shared low-level helper. Returns
// nil when the file is missing, malformed, or written by a newer CLI. Ports
// WorkflowEngine._load_project_integration.
func (e *WorkflowEngine) loadProjectIntegration() *string {
	st, rerr := istate.TryReadIntegrationJSON(e.ProjectRoot)
	if st == nil || rerr != nil {
		return nil
	}
	return istate.DefaultIntegrationKey(st)
}

// coerceInput coerces a provided input value to the declared type. Ports
// WorkflowEngine._coerce_input; a coercion failure returns a *WorkflowValueError.
func coerceInput(name string, value any, inputDef map[string]any) (any, error) {
	var inputType any = "string"
	if v, ok := inputDef["type"]; ok {
		inputType = v
	}
	enumValues := inputDef["enum"]

	switch inputType {
	case "number":
		if _, isBool := value.(bool); isBool {
			return nil, verr("Input %s expected a number, got %s.", pyRepr(name), pyRepr(value))
		}
		f, ok := toFloat(value)
		if !ok {
			return nil, verr("Input %s expected a number, got %s.", pyRepr(name), pyRepr(value))
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			// Python has already reassigned value to the float here.
			return nil, verr("Input %s expected a number, got %s.", pyRepr(name), pyRepr(f))
		}
		if f == math.Trunc(f) && f >= -9.223372036854775e18 && f <= 9.223372036854775e18 {
			value = int(f)
		} else {
			value = f
		}
	case "boolean":
		if s, ok := value.(string); ok {
			ls := strings.ToLower(s)
			if ls == "true" || ls == "1" || ls == "yes" {
				value = true
			} else if ls == "false" || ls == "0" || ls == "no" {
				value = false
			} else {
				return nil, verr("Input %s expected a boolean, got %s.", pyRepr(name), pyRepr(value))
			}
		} else if _, ok := value.(bool); !ok {
			return nil, verr("Input %s expected a boolean, got %s.", pyRepr(name), pyRepr(value))
		}
	case "string":
		if _, ok := value.(string); !ok {
			return nil, verr("Input %s expected a string, got %s.", pyRepr(name), pyRepr(value))
		}
	}

	if enumValues != nil {
		enumList, _ := enumValues.([]any)
		found := false
		for _, ev := range enumList {
			if pyEqual(value, ev) {
				found = true
				break
			}
		}
		if !found {
			return nil, verr("Input %s value %s not in allowed values: %s.", pyRepr(name), pyRepr(value), pyReprValue(enumValues))
		}
	}

	return value, nil
}

// ListRuns lists all workflow runs in the project. Ports
// WorkflowEngine.list_runs.
func (e *WorkflowEngine) ListRuns() ([]map[string]any, error) {
	runsDir := filepath.Join(e.ProjectRoot, ".specify", "workflows", "runs")
	if !pathExists(runsDir) {
		return []map[string]any{}, nil
	}

	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		names = append(names, ent.Name())
	}
	sort.Strings(names)

	runs := []map[string]any{}
	for _, name := range names {
		runDir := filepath.Join(runsDir, name)
		info, err := os.Stat(runDir)
		if err != nil || !info.IsDir() {
			continue
		}
		statePath := filepath.Join(runDir, "state.json")
		if !pathExists(statePath) {
			continue
		}
		content, err := os.ReadFile(statePath)
		if err != nil {
			return nil, err
		}
		decoded, err := decodeOrdered(content)
		if err != nil {
			return nil, err
		}
		if obj, ok := decoded.(*orderedObject); ok {
			runs = append(runs, orderedToMap(obj))
		}
	}
	return runs, nil
}

// -- helpers --------------------------------------------------------------

// engineOr returns the first truthy value (Python bool()) among all but the last
// operand, else the last operand. Ports Python's `a or b or c` chain used to
// build a step's recorded result.
func engineOr(vals ...any) any {
	for i, v := range vals {
		if i == len(vals)-1 {
			return v
		}
		if pyBool(v) {
			return v
		}
	}
	return nil
}

// emptyToNil maps an empty string to nil, so a workflow-level default of "" (no
// default declared) participates in engineOr as Python's None would.
func emptyToNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// cfgGet returns m[key], or def when key is absent (Python dict.get(key, def)).
func cfgGet(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// mapWithout returns a shallow copy of m without key.
func mapWithout(m map[string]any, key string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// shallowCopyMap returns a shallow copy of m (Python dict(m)).
func shallowCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mapToOrdered wraps a Go map as an *orderedObject with sorted keys, for stable
// JSON persistence of inputs.
func mapToOrdered(m map[string]any) *orderedObject {
	o := newOrderedObject()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		o.Set(k, m[k])
	}
	return o
}

// toStepMaps converts a []map[string]any of nested steps (StepResult.NextSteps
// already carries that type; this returns it directly).
func toStepMaps(steps []map[string]any) []map[string]any {
	return steps
}

// sameStepsMap reports whether two step-result maps are the same underlying map.
func sameStepsMap(a, b map[string]map[string]any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// orderedGetStr returns o[key] coerced to a string (empty when absent/null).
func orderedGetStr(o *orderedObject, key string) string {
	if v, ok := o.Get(key); ok && v != nil {
		return pyStr(v)
	}
	return ""
}

// isNumeric reports whether v is a numeric (non-bool) scalar and returns its
// float value.
func isNumeric(v any) (float64, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

// pyEqual compares two values with Python `==` semantics for the scalar types a
// YAML load produces: numeric cross-type equality (1 == 1.0), else structural
// equality.
func pyEqual(a, b any) bool {
	if an, aok := isNumeric(a); aok {
		if bn, bok := isNumeric(b); bok {
			return an == bn
		}
	}
	return reflect.DeepEqual(a, b)
}

// pyReprValue mirrors Python str()/repr() of a scalar or list value (used for
// the enum error message).
func pyReprValue(v any) string {
	if list, ok := v.([]any); ok {
		parts := make([]string, len(list))
		for i, e := range list {
			parts[i] = pyReprValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return pyRepr(v)
}
