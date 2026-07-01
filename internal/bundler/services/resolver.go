// This file ports resolver.py: expand a bundle manifest into a concrete,
// ordered install plan.
//
// The plan the resolver produces is the single source of truth shared by
// `info` (preview) and `install` (execution) so the two never diverge
// (SC-002 transparency). Resolution also enforces the SpecKit version gate
// (FR-016) and the integration-compatibility check (FR-019).
package services

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// InstallPlan mirrors the InstallPlan dataclass.
type InstallPlan struct {
	BundleID string
	Version  string
	Role     string
	// EffectiveIntegration is nil when the plan targets no integration.
	EffectiveIntegration *string
	Components           []models.ComponentRef
	Warnings             []string
}

// ComponentCount mirrors the component_count property.
func (p *InstallPlan) ComponentCount() int {
	return len(p.Components)
}

// Grouped mirrors grouped(): the four known kinds are always present (as
// possibly-empty lists) so callers can render every section. Go map iteration
// order is nondeterministic, unlike Python's insertion-ordered dict; callers
// needing ordered output should iterate models.COMPONENT_KINDS rather than
// ranging this map.
func (p *InstallPlan) Grouped() map[string][]models.ComponentRef {
	groups := map[string][]models.ComponentRef{
		"extensions": {},
		"presets":    {},
		"steps":      {},
		"workflows":  {},
	}
	for _, component := range p.Components {
		groups[component.Kind] = append(groups[component.Kind], component)
	}
	return groups
}

// ResolveInstallPlan mirrors resolve_install_plan: expand manifest into an
// InstallPlan, enforcing gates.
//
// Returns a bundler error when a hard gate fails (version gate, integration
// clash). Soft issues are collected in plan.Warnings.
//
// integrationExplicit signals that activeIntegration came from an explicit
// --integration override rather than project auto-detection. When a bundle pins
// an integration but the project's active integration cannot be determined
// (activeIntegration is nil) and the caller did not supply an explicit override,
// resolution fails instead of silently adopting the bundle's required
// integration (FR-019 guard).
func ResolveInstallPlan(
	manifest *models.BundleManifest,
	speckitVersion string,
	activeIntegration *string,
	integrationExplicit bool,
	enforceVersion bool,
) (*InstallPlan, error) {
	structural := manifest.StructuralErrors()
	if len(structural) > 0 {
		return nil, bundler.NewError(
			"Cannot resolve an invalid manifest:\n  - " + strings.Join(structural, "\n  - "))
	}

	// FR-016: SpecKit version gate — refuse incompatible installs.
	if enforceVersion && manifest.Requires.SpeckitVersion != "" {
		ok, err := lib.Satisfies(speckitVersion, manifest.Requires.SpeckitVersion)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, bundler.NewError(fmt.Sprintf(
				"Bundle '%s' requires Spec Kit %s, but this project uses %s. "+
					"Update Spec Kit or choose a compatible bundle.",
				manifest.Bundle.ID, manifest.Requires.SpeckitVersion, speckitVersion))
		}
	}

	// FR-019: integration-compatibility — a bundle that pins a different
	// integration than the project's active one halts (no silent change).
	effectiveIntegration := activeIntegration
	if manifest.Integration != nil {
		required := manifest.Integration.ID
		if auxTruthy(activeIntegration) && required != *activeIntegration {
			return nil, bundler.NewError(fmt.Sprintf(
				"Bundle '%s' targets integration '%s', but this project's active "+
					"integration is '%s'. Installing it would conflict; aborting with "+
					"no changes.",
				manifest.Bundle.ID, required, *activeIntegration))
		}
		if activeIntegration == nil && !integrationExplicit {
			return nil, bundler.NewError(fmt.Sprintf(
				"Bundle '%s' targets integration '%s', but this project's active "+
					"integration could not be determined (missing or unreadable "+
					".specify/integration.json). Re-run with '--integration' to confirm "+
					"the target, or repair the project before installing.",
				manifest.Bundle.ID, required))
		}
		effectiveIntegration = &required
	}

	warnings := []string{}
	if len(manifest.Requires.Tools) > 0 {
		warnings = append(warnings, "Requires external tools: "+strings.Join(manifest.Requires.Tools, ", "))
	}
	if len(manifest.Requires.MCP) > 0 {
		warnings = append(warnings, "Requires MCP servers: "+strings.Join(manifest.Requires.MCP, ", "))
	}

	return &InstallPlan{
		BundleID:             manifest.Bundle.ID,
		Version:              manifest.Bundle.Version,
		Role:                 manifest.Bundle.Role,
		EffectiveIntegration: effectiveIntegration,
		Components:           append([]models.ComponentRef{}, manifest.Components()...),
		Warnings:             warnings,
	}, nil
}

// LoadManifestFromDir mirrors load_manifest_from_dir: load bundle.yml from a
// bundle directory. The error message uses the raw (unresolved) bundleDir,
// matching Python.
func LoadManifestFromDir(bundleDir string) (*models.BundleManifest, error) {
	manifestPath := filepath.Join(bundleDir, "bundle.yml")
	if !auxExists(manifestPath) {
		return nil, bundler.NewError(fmt.Sprintf("No bundle.yml found in '%s'.", bundleDir))
	}
	return models.BundleManifestFromFile(manifestPath)
}

// auxTruthy mirrors Python truthiness for an optional string: nil (None) and
// the empty string are both falsy.
func auxTruthy(s *string) bool {
	return s != nil && *s != ""
}

// auxExists reports whether a path exists (mirrors Path.exists()).
func auxExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
