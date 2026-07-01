// This file ports primitives.py: bridge from bundler component kinds to existing
// primitive managers.
//
// The bundler does not own install logic; it routes each component to the
// existing Spec Kit primitive machinery so a bundle install behaves exactly as a
// sequence of `specify <primitive> add` calls would (Principle I: never
// reimplement or fake primitive behaviour).
//
// Routing strategy per kind:
//
//   - presets / extensions — wired through their reusable managers
//     (InstallFromDirectory / InstallFromZip). Bundled assets shipped with Spec
//     Kit install fully offline; catalog assets are fetched only when network
//     access is permitted.
//   - workflows / steps — their install/remove orchestration lives in the CLI
//     command layer rather than a reusable service method, so the bundler
//     delegates to those existing command callables in-process (with the project
//     root as the working directory) instead of duplicating their download and
//     validation logic.
//
// DEVIATION (bundled assets): Python's _locate_bundled_{preset,extension} return
// a real on-disk directory inside the installed wheel that InstallFromDirectory
// copies from. Here bundled assets live in the embedded core_pack, so the
// bundled-install path materializes the embedded subtree into a temp directory
// first, then calls InstallFromDirectory. Behaviour is identical. This mirrors
// the same deviation documented in internal/presets and internal/extensions.
package services

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/assets"
	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
	"github.com/sorins/go-speckit/internal/extensions"
	"github.com/sorins/go-speckit/internal/presets"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/sorins/go-speckit/internal/workflows"
)

// DefaultPriority mirrors DEFAULT_PRIORITY.
const DefaultPriority = 10

// KindManager mirrors the _KindManager Protocol: a component-kind-scoped
// install/remove adapter (the project root is bound at construction time).
type KindManager interface {
	IsInstalled(component models.ComponentRef) bool
	Install(component models.ComponentRef) error
	Remove(component models.ComponentRef) error
}

// PrimitiveManager mirrors primitive_manager: route a component kind to its
// KindManager.
func PrimitiveManager(kind string, projectRoot string, allowNetwork bool) (KindManager, error) {
	switch kind {
	case "presets":
		return newPresetKindManager(projectRoot, allowNetwork), nil
	case "extensions":
		return newExtensionKindManager(projectRoot, allowNetwork), nil
	case "workflows":
		return newWorkflowKindManager(projectRoot, allowNetwork), nil
	case "steps":
		return newStepKindManager(projectRoot, allowNetwork), nil
	}
	return nil, bundler.NewError(fmt.Sprintf("Unknown component kind '%s'.", kind))
}

// auxAssertPinnedVersion mirrors _assert_pinned_version: refuse to install when
// the catalog version differs from the manifest pin.
//
// Bundle manifests pin component versions for reproducibility; installing
// whatever the active catalog currently serves would silently violate the pin.
// When the catalog advertises no version we cannot enforce the pin, so
// installation proceeds (the catalog, not the bundler, owns that gap).
func auxAssertPinnedVersion(kind, componentID string, pinned *string, advertised any) error {
	if pinned == nil || *pinned == "" || advertised == nil {
		return nil
	}
	actual := strings.TrimSpace(auxStr(advertised))
	if actual == "" {
		return nil
	}
	// Mirror `parse_version(actual) == parse_version(pinned)` with a fallback to
	// raw string equality when either side is unparseable (BundlerError branch).
	var matches bool
	if ok, err := lib.Satisfies(actual, "=="+*pinned); err != nil {
		matches = actual == strings.TrimSpace(*pinned)
	} else {
		matches = ok
	}
	if !matches {
		return bundler.NewError(fmt.Sprintf(
			"%s '%s' is pinned to version %s in the bundle manifest, but the active "+
				"catalog serves %s. Update the bundle's pinned version or the catalog "+
				"before installing.",
			kind, componentID, *pinned, actual))
	}
	return nil
}

// ---------------------------------------------------------------------------
// presets
// ---------------------------------------------------------------------------

type presetKindManager struct {
	root         string
	allowNetwork bool
	manager      *presets.PresetManager
}

func newPresetKindManager(projectRoot string, allowNetwork bool) *presetKindManager {
	return &presetKindManager{
		root:         projectRoot,
		allowNetwork: allowNetwork,
		manager:      presets.NewPresetManager(projectRoot),
	}
}

func (m *presetKindManager) IsInstalled(component models.ComponentRef) bool {
	return m.manager.GetPack(component.ID) != nil
}

func (m *presetKindManager) Install(component models.ComponentRef) error {
	speckitVersion := version.Get()
	priority := DefaultPriority
	if component.Priority != nil {
		priority = *component.Priority
	}

	if bundled := assets.LocateBundledPreset(component.ID); bundled != "" {
		dir, cleanup, err := auxMaterializeBundled(bundled)
		if err != nil {
			return err
		}
		defer cleanup()
		if _, err := m.manager.InstallFromDirectory(dir, speckitVersion, priority); err != nil {
			return err
		}
		return nil
	}

	if !m.allowNetwork {
		return bundler.NewError(fmt.Sprintf(
			"Preset '%s' is not bundled and network access is disabled; re-run "+
				"without --offline or install it first with 'specify preset add %s'.",
			component.ID, component.ID))
	}

	catalog := presets.NewPresetCatalog(m.root)
	info := catalog.GetPackInfo(component.ID)
	if len(info) == 0 {
		return bundler.NewError(fmt.Sprintf("Preset '%s' not found in any catalog.", component.ID))
	}
	if !auxMapTruthy(info, "_install_allowed", true) {
		return bundler.NewError(fmt.Sprintf(
			"Preset '%s' is from a discovery-only catalog; installation is not allowed.",
			component.ID))
	}
	if err := auxAssertPinnedVersion("Preset", component.ID, component.Version, info["version"]); err != nil {
		return err
	}
	zipPath, err := catalog.DownloadPack(component.ID, "")
	if err != nil {
		return err
	}
	defer func() {
		if auxExists(zipPath) {
			_ = os.Remove(zipPath)
		}
	}()
	if _, err := m.manager.InstallFromZip(zipPath, speckitVersion, priority); err != nil {
		return err
	}
	return nil
}

func (m *presetKindManager) Remove(component models.ComponentRef) error {
	if _, err := m.manager.Remove(component.ID); err != nil {
		return bundler.NewError(fmt.Sprintf("Failed to remove preset '%s': %s", component.ID, err))
	}
	return nil
}

// ---------------------------------------------------------------------------
// extensions
// ---------------------------------------------------------------------------

type extensionKindManager struct {
	root         string
	allowNetwork bool
	manager      *extensions.ExtensionManager
}

func newExtensionKindManager(projectRoot string, allowNetwork bool) *extensionKindManager {
	return &extensionKindManager{
		root:         projectRoot,
		allowNetwork: allowNetwork,
		manager:      extensions.NewExtensionManager(projectRoot),
	}
}

func (m *extensionKindManager) IsInstalled(component models.ComponentRef) bool {
	return m.manager.Registry().IsInstalled(component.ID)
}

func (m *extensionKindManager) Install(component models.ComponentRef) error {
	speckitVersion := version.Get()
	priority := DefaultPriority
	if component.Priority != nil {
		priority = *component.Priority
	}

	if bundled := assets.LocateBundledExtension(component.ID); bundled != "" {
		dir, cleanup, err := auxMaterializeBundled(bundled)
		if err != nil {
			return err
		}
		defer cleanup()
		// register_commands=True, link_commands=False, force=False (Python
		// install_from_directory(bundled, speckit_version, priority=priority)).
		if _, err := m.manager.InstallFromDirectory(dir, speckitVersion, true, priority, false, false); err != nil {
			return err
		}
		return nil
	}

	if !m.allowNetwork {
		return bundler.NewError(fmt.Sprintf(
			"Extension '%s' is not bundled and network access is disabled; re-run "+
				"without --offline or install it first with 'specify extension add %s'.",
			component.ID, component.ID))
	}

	catalog := extensions.NewExtensionCatalog(m.root)
	info, err := catalog.GetExtensionInfo(component.ID)
	if err != nil {
		return err
	}
	if len(info) == 0 {
		return bundler.NewError(fmt.Sprintf("Extension '%s' not found in any catalog.", component.ID))
	}
	if !auxMapTruthy(info, "_install_allowed", true) {
		return bundler.NewError(fmt.Sprintf(
			"Extension '%s' is from a discovery-only catalog; installation is not allowed.",
			component.ID))
	}
	if err := auxAssertPinnedVersion("Extension", component.ID, component.Version, info["version"]); err != nil {
		return err
	}
	zipPath, err := catalog.DownloadExtension(component.ID, "")
	if err != nil {
		return err
	}
	defer func() {
		if auxExists(zipPath) {
			_ = os.Remove(zipPath)
		}
	}()
	if _, err := m.manager.InstallFromZip(zipPath, speckitVersion, priority, false); err != nil {
		return err
	}
	return nil
}

func (m *extensionKindManager) Remove(component models.ComponentRef) error {
	if _, err := m.manager.Remove(component.ID, false); err != nil {
		return bundler.NewError(fmt.Sprintf("Failed to remove extension '%s': %s", component.ID, err))
	}
	return nil
}

// ---------------------------------------------------------------------------
// workflows
// ---------------------------------------------------------------------------

type workflowKindManager struct {
	root         string
	allowNetwork bool
	registry     *workflows.WorkflowRegistry
}

func newWorkflowKindManager(projectRoot string, allowNetwork bool) *workflowKindManager {
	return &workflowKindManager{
		root:         projectRoot,
		allowNetwork: allowNetwork,
		registry:     workflows.NewWorkflowRegistry(projectRoot),
	}
}

func (m *workflowKindManager) IsInstalled(component models.ComponentRef) bool {
	return m.registry.IsInstalled(component.ID)
}

func (m *workflowKindManager) Install(component models.ComponentRef) error {
	if !m.allowNetwork && !auxWorkflowIsBundled(component.ID) {
		return bundler.NewError(fmt.Sprintf(
			"Workflow '%s' installs from a catalog and network access is disabled; "+
				"re-run without --offline or install it first with "+
				"'specify workflow add %s'.",
			component.ID, component.ID))
	}
	if err := m.assertPinnedVersion(component); err != nil {
		return err
	}
	return auxDelegateCommand(m.root, "install", fmt.Sprintf("workflow '%s'", component.ID),
		func() error { return workflows.WorkflowAdd(component.ID) })
}

func (m *workflowKindManager) assertPinnedVersion(component models.ComponentRef) error {
	if component.Version == nil || *component.Version == "" {
		return nil
	}
	info, err := workflows.NewWorkflowCatalog(m.root).GetWorkflowInfo(component.ID)
	if err != nil {
		// catalog unreachable: cannot enforce
		return nil
	}
	if len(info) > 0 {
		return auxAssertPinnedVersion("Workflow", component.ID, component.Version, info["version"])
	}
	return nil
}

func (m *workflowKindManager) Remove(component models.ComponentRef) error {
	return auxDelegateCommand(m.root, "remove", fmt.Sprintf("workflow '%s'", component.ID),
		func() error { return workflows.WorkflowRemove(component.ID) })
}

// auxWorkflowIsBundled mirrors _WorkflowKindManager._is_bundled: a workflow that
// ships with Spec Kit installs fully offline.
func auxWorkflowIsBundled(workflowID string) bool {
	return assets.LocateBundledWorkflow(workflowID) != ""
}

// ---------------------------------------------------------------------------
// steps
// ---------------------------------------------------------------------------

type stepKindManager struct {
	root         string
	allowNetwork bool
	registry     *workflows.StepRegistry
}

func newStepKindManager(projectRoot string, allowNetwork bool) *stepKindManager {
	return &stepKindManager{
		root:         projectRoot,
		allowNetwork: allowNetwork,
		registry:     workflows.NewStepRegistry(projectRoot),
	}
}

func (m *stepKindManager) IsInstalled(component models.ComponentRef) bool {
	return m.registry.IsInstalled(component.ID)
}

func (m *stepKindManager) Install(component models.ComponentRef) error {
	if !m.allowNetwork {
		return bundler.NewError(fmt.Sprintf(
			"Step '%s' installs from a catalog and network access is disabled; "+
				"re-run without --offline or install it first with "+
				"'specify workflow step add %s'.",
			component.ID, component.ID))
	}
	return auxDelegateCommand(m.root, "install", fmt.Sprintf("step '%s'", component.ID),
		func() error { return workflows.WorkflowStepAdd(component.ID) })
}

func (m *stepKindManager) Remove(component models.ComponentRef) error {
	return auxDelegateCommand(m.root, "remove", fmt.Sprintf("step '%s'", component.ID),
		func() error { return workflows.WorkflowStepRemove(component.ID) })
}

// ---------------------------------------------------------------------------
// delegation + bundled-asset helpers
// ---------------------------------------------------------------------------

// auxDelegateCommand mirrors the combination of _chdir + _delegate_command: run
// the delegated command callable with projectRoot as the working directory
// (the delegated workflow/step callables resolve the project via the current
// working directory), translating a failure into a bundler error. The working
// directory is always restored.
func auxDelegateCommand(projectRoot, action, label string, call func() error) error {
	previous, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(projectRoot); err != nil {
		return err
	}
	defer func() { _ = os.Chdir(previous) }()
	if err := call(); err != nil {
		return bundler.NewError(fmt.Sprintf("Failed to %s %s.", action, label))
	}
	return nil
}

// auxMaterializeBundled copies an embedded bundled-asset subtree (rooted at
// embeddedRoot, e.g. "presets/<id>") into a fresh temp directory and returns
// that directory plus a cleanup func. See the bundled-assets DEVIATION note.
func auxMaterializeBundled(embeddedRoot string) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "speckit-bundle-primitive-")
	if err != nil {
		return "", func() {}, err
	}
	if err := auxMaterializeEmbeddedDir(embeddedRoot, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", func() {}, err
	}
	return tmp, func() { _ = os.RemoveAll(tmp) }, nil
}

// auxMaterializeEmbeddedDir writes the embedded core_pack subtree rooted at
// embeddedRoot into destDir (mirrors internal/presets.materializeEmbeddedDir,
// which is unexported there).
func auxMaterializeEmbeddedDir(embeddedRoot, destDir string) error {
	fsys := assets.CorePack()
	return fs.WalkDir(fsys, embeddedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := "."
		if p != embeddedRoot {
			rel = strings.TrimPrefix(p, embeddedRoot+"/")
		}
		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

// auxStr mirrors Python str(value) for the version-pin check: strings pass
// through, everything else uses Go's default rendering (catalog-advertised
// versions are always strings in practice).
func auxStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// auxMapTruthy mirrors `info.get(key, def)` evaluated for truthiness: a missing
// key yields def; a present value is tested with Python truthiness.
func auxMapTruthy(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok {
		return def
	}
	return auxAnyTruthy(v)
}

// auxAnyTruthy mirrors Python truthiness for an arbitrary scalar.
func auxAnyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	default:
		return true
	}
}
