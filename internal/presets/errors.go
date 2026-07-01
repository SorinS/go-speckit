// Package presets ports src/specify_cli/presets/__init__.py — the Spec Kit
// preset subsystem core (manifest parsing/validation, the installed-preset
// registry, the multi-catalog fetcher, the priority-stack template resolver
// with composition strategies, and the preset lifecycle manager). CLI command
// wiring lives elsewhere; this package provides the reusable machinery.
//
// Presets are self-contained, versioned collections of templates (artifact,
// command, and script templates) that customize the Spec-Driven Development
// workflow. They mirror the sibling extension subsystem and share its catalog
// stack, registry, and command-registration infrastructure.
package presets

// ErrorKind distinguishes the preset error hierarchy. Python defines
// PresetError (base), PresetValidationError(PresetError), and
// PresetCompatibilityError(PresetError); callers catch either the base
// (matching all three) or PresetValidationError specifically. A single Go type
// carrying a Kind reproduces that subclass relationship: every value is a
// *PresetError (so "except PresetError" matches all), and Kind identifies the
// subclass for the narrower catches.
type ErrorKind int

const (
	// KindBase corresponds to PresetError.
	KindBase ErrorKind = iota
	// KindValidation corresponds to PresetValidationError.
	KindValidation
	// KindCompatibility corresponds to PresetCompatibilityError.
	KindCompatibility
)

// PresetError is the base exception for preset-related errors. It stands in for
// the whole PresetError/PresetValidationError/PresetCompatibilityError
// hierarchy; Kind identifies which subclass a value represents.
type PresetError struct {
	Message string
	Kind    ErrorKind
}

func (e *PresetError) Error() string { return e.Message }

func newPresetError(msg string) *PresetError {
	return &PresetError{Message: msg, Kind: KindBase}
}

func newPresetValidationError(msg string) *PresetError {
	return &PresetError{Message: msg, Kind: KindValidation}
}

func newPresetCompatibilityError(msg string) *PresetError {
	return &PresetError{Message: msg, Kind: KindCompatibility}
}

// asPresetError reports whether err is any *PresetError (mirrors
// "except PresetError").
func asPresetError(err error) (*PresetError, bool) {
	pe, ok := err.(*PresetError)
	return pe, ok
}

// isPresetValidationError reports whether err is a PresetValidationError
// (mirrors "except PresetValidationError").
func isPresetValidationError(err error) bool {
	pe, ok := err.(*PresetError)
	return ok && pe.Kind == KindValidation
}

// Template-type and strategy vocabularies (module-level sets in Python).
var validPresetTemplateTypes = map[string]bool{
	"template": true,
	"command":  true,
	"script":   true,
}

var validPresetStrategies = map[string]bool{
	"replace": true,
	"prepend": true,
	"append":  true,
	"wrap":    true,
}

// Scripts only support replace and wrap (prepend/append don't make semantic
// sense for executable code).
var validScriptStrategies = map[string]bool{
	"replace": true,
	"wrap":    true,
}
