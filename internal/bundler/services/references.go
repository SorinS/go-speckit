// This file ports references.py: resolve bundle component references against
// real, available components.
//
// Used by `specify bundle validate` (FR-005 / SC-007) to confirm that every
// declared component points at something installable. Resolution is
// offline-first: a reference resolves when the component is bundled with Spec
// Kit or already installed in the project; catalog sources are consulted only
// when network access is permitted. Offline runs that cannot confirm a reference
// downgrade to a warning rather than a false failure, while definitively-unknown
// references always error.
package services

import (
	"fmt"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/bundler/models"
	"github.com/sorins/go-speckit/internal/extensions"
	"github.com/sorins/go-speckit/internal/presets"
	"github.com/sorins/go-speckit/internal/workflows"
)

// resolvedLocally mirrors _resolved_locally: a reference resolves when the
// component is bundled with Spec Kit or already installed in the project.
func resolvedLocally(root string, component models.ComponentRef) bool {
	switch component.Kind {
	case "presets":
		if assets.LocateBundledPreset(component.ID) != "" {
			return true
		}
		return presets.NewPresetManager(root).GetPack(component.ID) != nil
	case "extensions":
		if assets.LocateBundledExtension(component.ID) != "" {
			return true
		}
		return extensions.NewExtensionManager(root).Registry().IsInstalled(component.ID)
	case "workflows":
		if assets.LocateBundledWorkflow(component.ID) != "" {
			return true
		}
		return workflows.NewWorkflowRegistry(root).IsInstalled(component.ID)
	case "steps":
		return workflows.NewStepRegistry(root).IsInstalled(component.ID)
	}
	return false
}

// resolvedInCatalog mirrors _resolved_in_catalog: return (found, consulted).
// consulted is false when a catalog could not be consulted (Python None); found
// is meaningful only when consulted is true.
func resolvedInCatalog(root string, component models.ComponentRef) (found bool, consulted bool) {
	switch component.Kind {
	case "presets":
		info := presets.NewPresetCatalog(root).GetPackInfo(component.ID)
		return len(info) > 0, true
	case "extensions":
		info, err := extensions.NewExtensionCatalog(root).GetExtensionInfo(component.ID)
		if err != nil {
			return false, false
		}
		return len(info) > 0, true
	case "workflows":
		info, err := workflows.NewWorkflowCatalog(root).GetWorkflowInfo(component.ID)
		if err != nil {
			return false, false
		}
		return len(info) > 0, true
	case "steps":
		info, err := workflows.NewStepCatalog(root).GetStepInfo(component.ID)
		if err != nil {
			return false, false
		}
		return len(info) > 0, true
	}
	return false, false
}

// MakeReferenceChecker mirrors make_reference_checker: build a ReferenceChecker
// for ValidateManifest.
//
// Returns an error string for a reference that is definitively unresolvable, ""
// otherwise. Unverifiable references (offline, or an unreachable catalog) append
// a note to *warnings and pass.
func MakeReferenceChecker(projectRoot string, allowNetwork bool, warnings *[]string) ReferenceChecker {
	return func(component models.ComponentRef) string {
		if resolvedLocally(projectRoot, component) {
			return ""
		}

		if allowNetwork {
			found, consulted := resolvedInCatalog(projectRoot, component)
			if consulted && found {
				return ""
			}
			if consulted && !found {
				return fmt.Sprintf(
					"%s '%s' is not bundled, installed, or present in any active catalog.",
					auxSingular(component.Kind), component.ID)
			}
			*warnings = append(*warnings, fmt.Sprintf(
				"Could not verify %s '%s' (catalog unreachable); reference left unchecked.",
				auxSingular(component.Kind), component.ID))
			return ""
		}

		*warnings = append(*warnings, fmt.Sprintf(
			"Could not verify %s '%s' offline (not bundled or installed); "+
				"re-run validate online to check catalogs.",
			auxSingular(component.Kind), component.ID))
		return ""
	}
}
