// Registry of workflow step types.
//
// Faithful Go port of the STEP_REGISTRY mechanism in
// src/specify_cli/workflows/__init__.py from the Python spec-kit CLI. In
// Python, STEP_REGISTRY maps a step's type_key to a shared StepBase instance,
// _register_step raises ValueError for empty keys and KeyError for duplicates,
// and get_step_type returns the registered step or None.
//
// In Go, the 11 built-in step types self-register from their package init()
// functions via RegisterStep, mirroring Python's _register_builtin_steps().
package workflows

import (
	"fmt"
	"sort"
)

// stepRegistry maps a step type_key to a constructor that builds a StepBase.
//
// This is the Go analogue of Python's STEP_REGISTRY dict. It is populated at
// package init time (import side effects), so no locking is required for reads
// once initialization completes.
var stepRegistry = map[string]func() StepBase{}

// RegisterStep registers a step type constructor under kind (its type_key).
//
// It mirrors Python's _register_step: it panics if kind is empty (Python
// ValueError: "Cannot register step type with an empty type_key.") or if kind
// is already registered (Python KeyError). Panicking is the idiomatic choice
// for init()-time registration where a duplicate or empty key is a programming
// error that must fail loudly at startup.
func RegisterStep(kind string, ctor func() StepBase) {
	if kind == "" {
		panic("workflows: cannot register step type with an empty type_key")
	}
	if _, exists := stepRegistry[kind]; exists {
		panic(fmt.Sprintf("workflows: step type with key %q is already registered", kind))
	}
	stepRegistry[kind] = ctor
}

// GetStep returns a step instance for the given type_key, or nil if no such
// step type is registered. Mirrors Python's get_step_type, which returns the
// registered StepBase or None.
func GetStep(kind string) StepBase {
	ctor, ok := stepRegistry[kind]
	if !ok {
		return nil
	}
	return ctor()
}

// RegisteredStepKinds returns the sorted list of registered step type_keys.
// The engine uses this as the set of valid step types (Python's
// _get_valid_step_types(), which reads STEP_REGISTRY.keys()).
func RegisteredStepKinds() []string {
	kinds := make([]string, 0, len(stepRegistry))
	for kind := range stepRegistry {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}
