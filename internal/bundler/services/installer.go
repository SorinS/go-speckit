// This file ports installer.py: apply an InstallPlan via existing primitive
// machinery.
//
// The actual component installation (extensions, presets, steps, workflows) is
// delegated to a PrimitiveInstaller so the bundler never re-implements primitive
// logic (Principle I) and integration tests can inject a deterministic, offline
// fake (Principle II/IV). The real adapter dispatches in-process to the existing
// extension/preset/step/workflow machinery.
//
// Installation is idempotent and stops on first failure with no partial record
// write (FR-018, SC partial-failure-stop).
package services

import (
	"errors"
	"fmt"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// PrimitiveInstaller is an adapter over the existing Spec Kit primitive
// install/remove machinery. Ports the PrimitiveInstaller Protocol. Install and
// Remove return an error instead of raising; a nil error means success.
type PrimitiveInstaller interface {
	IsInstalled(projectRoot string, component models.ComponentRef) bool
	Install(projectRoot string, component models.ComponentRef) error
	Remove(projectRoot string, component models.ComponentRef) error
}

// refresher is the optional refresh hook an installer may implement (mirrors
// Python's getattr(installer, "refresh", None)).
type refresher interface {
	Refresh(projectRoot string, component models.ComponentRef) error
}

// InstallResult mirrors the InstallResult dataclass.
type InstallResult struct {
	BundleID    string
	Installed   []models.ComponentRef
	Skipped     []models.ComponentRef
	Refreshed   []models.ComponentRef
	Uninstalled []models.ComponentRef
}

// Changed mirrors the changed property.
func (r *InstallResult) Changed() bool {
	return len(r.Installed) > 0 || len(r.Refreshed) > 0
}

// InstallBundle mirrors install_bundle: execute plan, recording provenance.
// Idempotent, with bounded rollback.
//
// Atomicity is scoped, not global: on failure only the components newly
// installed during *this* call are rolled back, and the provenance record is
// written solely on full success (a failure records nothing). Components that
// were already installed beforehand — including those re-applied when refresh is
// true — are never rolled back.
//
// When refresh is true (used by `specify bundle update`), components that are
// already installed are re-applied through the primitive machinery so they are
// brought up to the plan's pinned versions, rather than skipped.
//
// Pass manifest as nil to skip the conflict pre-check.
func InstallBundle(
	projectRoot string,
	plan *InstallPlan,
	installer PrimitiveInstaller,
	manifest *models.BundleManifest,
	refresh bool,
) (*InstallResult, error) {
	records, err := models.LoadRecords(projectRoot)
	if err != nil {
		return nil, err
	}

	if manifest != nil {
		report := DetectConflicts(manifest, plan.EffectiveIntegration, records)
		if report.HasBlockingConflict() {
			return nil, bundler.NewError(*report.IntegrationClash)
		}
	}

	result := &InstallResult{BundleID: plan.BundleID}
	existing := models.FindRecord(records, plan.BundleID)
	priorOurs := map[[2]string]struct{}{}
	if existing != nil {
		for _, c := range existing.ContributedComponents {
			priorOurs[[2]string{c.Kind, c.ID}] = struct{}{}
		}
	}
	// Components already attributed to a *different* installed bundle: these are
	// legitimately shareable (refcounted on removal), so this bundle may also
	// claim them. A component that is installed on disk but tracked by no bundle
	// was installed independently and must NOT be attributed here — otherwise
	// removing this bundle would uninstall it (collateral removal, FR-022).
	otherTracked := map[[2]string]struct{}{}
	for _, r := range records {
		if r.BundleID == plan.BundleID {
			continue
		}
		for _, c := range r.ContributedComponents {
			otherTracked[[2]string{c.Kind, c.ID}] = struct{}{}
		}
	}

	var contributed []models.ComponentRef
	var done []models.ComponentRef
	installErr := func() error {
		for _, component := range plan.Components {
			key := [2]string{component.Kind, component.ID}
			if installer.IsInstalled(projectRoot, component) {
				// A component is "ours" only when this bundle (or a sibling
				// bundle) already owns it. Independently-installed components are
				// never attributed and — crucially — never refreshed, so
				// `bundle update` cannot make collateral changes to things it
				// does not own (FR-022).
				_, ownedPrior := priorOurs[key]
				_, ownedOther := otherTracked[key]
				owned := ownedPrior || ownedOther
				if refresh && owned {
					if err := auxRefreshComponent(projectRoot, installer, component); err != nil {
						return err
					}
					result.Refreshed = append(result.Refreshed, component)
				} else {
					result.Skipped = append(result.Skipped, component)
				}
				if owned {
					contributed = append(contributed, component)
				}
				continue
			}
			if err := installer.Install(projectRoot, component); err != nil {
				return err
			}
			done = append(done, component)
			result.Installed = append(result.Installed, component)
			contributed = append(contributed, component)
		}
		return nil
	}()
	if installErr != nil {
		auxRollback(projectRoot, installer, done)
		var be *bundler.BundlerError
		if errors.As(installErr, &be) {
			return nil, installErr
		}
		return nil, bundler.NewError(fmt.Sprintf(
			"Failed to install bundle '%s': %s. No changes were recorded.",
			plan.BundleID, installErr))
	}

	// Preserve the original install time across refresh/update so `bundle list`
	// keeps reporting when the bundle was first installed.
	installedAt := ""
	if existing != nil {
		installedAt = existing.InstalledAt
	}
	record := models.NewInstalledBundleRecord(plan.BundleID, plan.Version, contributed, installedAt)
	if err := models.SaveRecords(projectRoot, models.UpsertRecord(records, record)); err != nil {
		return nil, err
	}
	return result, nil
}

// RemoveBundle mirrors remove_bundle: remove a bundle, uninstalling only
// components no other bundle still needs.
func RemoveBundle(
	projectRoot string,
	bundleID string,
	installer PrimitiveInstaller,
) (*InstallResult, error) {
	records, err := models.LoadRecords(projectRoot)
	if err != nil {
		return nil, err
	}
	var target *models.InstalledBundleRecord
	for i := range records {
		if records[i].BundleID == bundleID {
			target = &records[i]
			break
		}
	}
	if target == nil {
		return nil, bundler.NewError(fmt.Sprintf("Bundle '%s' is not installed.", bundleID))
	}

	stillNeeded := models.ComponentsStillNeeded(records, bundleID)
	result := &InstallResult{BundleID: bundleID}

	for _, component := range target.ContributedComponents {
		key := [2]string{component.Kind, component.ID}
		if _, ok := stillNeeded[key]; ok {
			result.Skipped = append(result.Skipped, component)
			continue
		}
		if installer.IsInstalled(projectRoot, component) {
			if err := installer.Remove(projectRoot, component); err != nil {
				return nil, err
			}
			result.Uninstalled = append(result.Uninstalled, component)
		} else {
			result.Skipped = append(result.Skipped, component)
		}
	}

	if err := models.SaveRecords(projectRoot, models.RemoveRecord(records, bundleID)); err != nil {
		return nil, err
	}
	return result, nil
}

// auxRefreshComponent mirrors _refresh_component: re-apply an already-installed
// component to bring it up to its pinned version. Prefers a primitive-provided
// refresh hook when available; otherwise falls back to a re-install through the
// existing idempotent install path.
func auxRefreshComponent(
	projectRoot string,
	installer PrimitiveInstaller,
	component models.ComponentRef,
) error {
	if r, ok := installer.(refresher); ok {
		return r.Refresh(projectRoot, component)
	}
	return installer.Install(projectRoot, component)
}

// auxRollback mirrors _rollback: best-effort removal in reverse order.
func auxRollback(
	projectRoot string,
	installer PrimitiveInstaller,
	done []models.ComponentRef,
) {
	for i := len(done) - 1; i >= 0; i-- {
		_ = installer.Remove(projectRoot, done[i])
	}
}
