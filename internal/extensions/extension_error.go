package extensions

// ExtensionError is the base exception for extension-related errors. Ports the
// Python ExtensionError(Exception).
//
// ValidationError and CompatibilityError embed ExtensionError and provide
// Unwrap so a caller can distinguish a specific subtype with errors.As while a
// broad `var ee *ExtensionError; errors.As(err, &ee)` still matches every
// extension error — mirroring Python's `except ExtensionError` catching its
// subclasses and `except ValidationError` catching only that subclass.
type ExtensionError struct{ Message string }

func (e *ExtensionError) Error() string { return e.Message }

// NewExtensionError constructs a base ExtensionError.
func NewExtensionError(message string) *ExtensionError { return &ExtensionError{Message: message} }

// ValidationError is raised when extension manifest validation fails. Ports
// ValidationError(ExtensionError).
type ValidationError struct{ ExtensionError }

// NewValidationError constructs a ValidationError.
func NewValidationError(message string) *ValidationError {
	return &ValidationError{ExtensionError{Message: message}}
}

// Unwrap lets errors.As(err, &*ExtensionError) match a ValidationError.
func (e *ValidationError) Unwrap() error { return &e.ExtensionError }

// CompatibilityError is raised when an extension is incompatible with the
// current environment. Ports CompatibilityError(ExtensionError).
type CompatibilityError struct{ ExtensionError }

// NewCompatibilityError constructs a CompatibilityError.
func NewCompatibilityError(message string) *CompatibilityError {
	return &CompatibilityError{ExtensionError{Message: message}}
}

// Unwrap lets errors.As(err, &*ExtensionError) match a CompatibilityError.
func (e *CompatibilityError) Unwrap() error { return &e.ExtensionError }

// newValidationErrorAsError is a `func(string) error` adapter used to wire the
// catalogs.CatalogStackBase error constructors (Python ERROR_TYPE /
// VALIDATION_ERROR_TYPE = ValidationError).
func newValidationErrorAsError(message string) error { return NewValidationError(message) }
