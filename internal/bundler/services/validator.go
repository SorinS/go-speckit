// This file ports validator.py: structural + reference validation for a bundle
// manifest.
//
// `specify bundle validate` reports whether a manifest is well-formed and all
// component references are resolvable. Structural checks come from the manifest
// model; reference resolution is optional (requires a resolver callback) so the
// command can run fully offline against pinned/local references.
package services

import (
	"errors"
	"fmt"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// ReferenceChecker mirrors `ReferenceChecker = Callable[[ComponentRef], str | None]`:
// returns "" when the reference is resolvable, or an error string otherwise.
type ReferenceChecker func(component models.ComponentRef) string

// ValidationReport mirrors the ValidationReport dataclass.
type ValidationReport struct {
	Errors   []string
	Warnings []string
}

// OK mirrors the ok property: no errors.
func (r *ValidationReport) OK() bool {
	return len(r.Errors) == 0
}

// Merge mirrors merge: extend this report with another's errors and warnings.
func (r *ValidationReport) Merge(other *ValidationReport) {
	r.Errors = append(r.Errors, other.Errors...)
	r.Warnings = append(r.Warnings, other.Warnings...)
}

// ValidateManifest mirrors validate_manifest. Pass a nil referenceChecker to
// skip reference resolution (structural checks only).
func ValidateManifest(manifest *models.BundleManifest, referenceChecker ReferenceChecker) *ValidationReport {
	report := &ValidationReport{Errors: []string{}, Warnings: []string{}}

	report.Errors = append(report.Errors, manifest.StructuralErrors()...)

	if manifest.Requires.SpeckitVersion != "" {
		if _, err := lib.ParseConstraint(manifest.Requires.SpeckitVersion); err != nil {
			var be *bundler.BundlerError
			if errors.As(err, &be) {
				report.Errors = append(report.Errors, fmt.Sprintf(
					"requires.speckit_version '%s' is not a valid constraint: %s",
					manifest.Requires.SpeckitVersion, be.Error()))
			} else {
				report.Errors = append(report.Errors, fmt.Sprintf(
					"requires.speckit_version '%s' is not a valid constraint: %s",
					manifest.Requires.SpeckitVersion, err))
			}
		}
	}

	if referenceChecker != nil {
		for _, component := range manifest.Components() {
			problem := referenceChecker(component)
			if problem != "" {
				report.Errors = append(report.Errors, fmt.Sprintf(
					"Unresolved reference %s: %s", component.Label(), problem))
			}
		}
	}

	return report
}
