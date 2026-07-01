// Package services ports src/specify_cli/bundler/services — the install
// pipeline behind the `specify bundle` command group: catalog stacking,
// reference resolution, manifest validation, plan resolution, conflict
// detection, primitive routing (install/remove), and artifact packaging.
//
// This file ports conflict.py: conflict detection across the installed-bundle
// stack. The single cross-bundle conflict point is the active integration
// (FR-019). Component-level overlaps (same preset id at different priorities,
// etc.) are resolved by the existing primitive machinery's own precedence
// rules, so the bundler only needs to guard the integration invariant and
// surface informational overlaps.
package services

import (
	"fmt"

	"github.com/sorins/go-speckit/internal/bundler/models"
)

// ConflictReport mirrors the ConflictReport dataclass.
type ConflictReport struct {
	// IntegrationClash carries a message when a hard clash exists (nil == none).
	IntegrationClash *string
	// Overlaps lists components already provided by another bundle.
	Overlaps []string
}

// HasBlockingConflict mirrors the has_blocking_conflict property.
func (r *ConflictReport) HasBlockingConflict() bool {
	return r.IntegrationClash != nil
}

// DetectConflicts mirrors detect_conflicts. activeIntegration is nil for a
// project whose active integration could not be determined.
func DetectConflicts(
	manifest *models.BundleManifest,
	activeIntegration *string,
	installed []models.InstalledBundleRecord,
) *ConflictReport {
	report := &ConflictReport{}

	if manifest.Integration != nil && auxTruthy(activeIntegration) {
		if manifest.Integration.ID != *activeIntegration {
			msg := fmt.Sprintf(
				"Bundle targets integration '%s' but the project's active integration is '%s'.",
				manifest.Integration.ID, *activeIntegration)
			report.IntegrationClash = &msg
		}
	}

	already := map[[2]string]string{}
	for _, record := range installed {
		for _, component := range record.ContributedComponents {
			already[[2]string{component.Kind, component.ID}] = record.BundleID
		}
	}

	for _, component := range manifest.Components() {
		owner, ok := already[[2]string{component.Kind, component.ID}]
		if ok && owner != "" && owner != manifest.Bundle.ID {
			report.Overlaps = append(report.Overlaps, fmt.Sprintf(
				"%s '%s' is already provided by bundle '%s'.",
				auxSingular(component.Kind), component.ID, owner))
		}
	}

	return report
}

// auxSingular mirrors Python's `kind[:-1]`: strip the trailing plural 's'.
func auxSingular(kind string) string {
	if len(kind) == 0 {
		return kind
	}
	return kind[:len(kind)-1]
}
