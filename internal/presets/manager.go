package presets

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
)

// PresetManager manages preset lifecycle: installation, removal, updates.
type PresetManager struct {
	projectRoot string
	presetsDir  string
	registry    *PresetRegistry
}

// NewPresetManager initializes a preset manager for a project root.
func NewPresetManager(projectRoot string) *PresetManager {
	presetsDir := filepath.Join(projectRoot, ".specify", "presets")
	return &PresetManager{
		projectRoot: projectRoot,
		presetsDir:  presetsDir,
		registry:    NewPresetRegistry(presetsDir),
	}
}

// checkCompatibility ports PresetManager.check_compatibility.
func (m *PresetManager) checkCompatibility(manifest *PresetManifest, speckitVersion string) error {
	required := manifest.RequiresSpeckitVersion()
	if !isValidSpecifierSet(required) {
		return newPresetCompatibilityError("Invalid version specifier: " + required)
	}
	if !util.VersionSatisfies(speckitVersion, required) {
		return newPresetCompatibilityError(fmt.Sprintf(
			"Preset requires spec-kit %s, but %s is installed.\nUpgrade spec-kit with: %s",
			required, speckitVersion, reinstallCommand))
	}
	return nil
}

// InstallFromDirectory installs a preset from a local directory. Ports
// PresetManager.install_from_directory.
func (m *PresetManager) InstallFromDirectory(sourceDir, speckitVersion string, priority int) (*PresetManifest, error) {
	if priority < 1 {
		return nil, newPresetValidationError("Priority must be a positive integer (1 or higher)")
	}

	manifestPath := filepath.Join(sourceDir, "preset.yml")
	manifest, err := NewPresetManifest(manifestPath)
	if err != nil {
		return nil, err
	}

	if err := m.checkCompatibility(manifest, speckitVersion); err != nil {
		return nil, err
	}

	if m.registry.isInstalled(manifest.ID()) {
		return nil, newPresetError(fmt.Sprintf(
			"Preset '%s' is already installed. Use 'specify preset remove %s' first.",
			manifest.ID(), manifest.ID()))
	}

	destDir := filepath.Join(m.presetsDir, manifest.ID())
	if pathExists(destDir) {
		if err := os.RemoveAll(destDir); err != nil {
			return nil, err
		}
	}
	if err := copyTree(sourceDir, destDir); err != nil {
		return nil, err
	}

	// Pre-register so composition resolution can see this preset in the stack.
	hash, err := manifest.GetHash()
	if err != nil {
		return nil, err
	}
	initialMeta := newOrderedObject()
	initialMeta.Set("version", manifest.Version())
	initialMeta.Set("source", "local")
	initialMeta.Set("manifest_hash", hash)
	initialMeta.Set("enabled", true)
	initialMeta.Set("priority", priority)
	initialMeta.Set("registered_commands", newOrderedObject())
	initialMeta.Set("registered_skills", []any{})
	if err := m.registry.add(manifest.ID(), initialMeta); err != nil {
		return nil, err
	}

	var registeredCommands map[string][]string
	var registeredSkills []string
	runErr := func() error {
		rc, err := m.registerCommands(manifest, destDir)
		if err != nil {
			return err
		}
		registeredCommands = rc
		if err := m.registry.update(manifest.ID(), wrapOrdered("registered_commands", orderedFromAgentMap(rc))); err != nil {
			return err
		}
		rs, err := m.registerSkills(manifest, destDir)
		if err != nil {
			return err
		}
		registeredSkills = rs
		if err := m.registry.update(manifest.ID(), wrapOrdered("registered_skills", stringsToAnyList(rs))); err != nil {
			return err
		}
		return nil
	}()
	if runErr != nil {
		if len(registeredCommands) > 0 {
			m.unregisterCommands(registeredCommands)
		}
		if len(registeredSkills) > 0 {
			m.unregisterSkills(registeredSkills, destDir)
		}
		_ = os.RemoveAll(destDir)
		_ = m.registry.remove(manifest.ID())
		return nil, runErr
	}

	// Reconcile all affected commands from the full priority stack.
	extensionsDir := filepath.Join(m.projectRoot, ".specify", "extensions")
	var cmdNames []string
	for _, t := range manifest.Templates() {
		if asString(t["type"]) != "command" {
			continue
		}
		name := asString(t["name"])
		parts := strings.Split(name, ".")
		if len(parts) >= 3 && parts[0] == "speckit" {
			extID := parts[1]
			if !isDir(filepath.Join(extensionsDir, extID)) {
				continue
			}
		}
		cmdNames = append(cmdNames, name)
	}
	if len(cmdNames) > 0 {
		msg := "Post-install reconciliation failed for " + manifest.ID() + ": %v. " +
			"Agent command files may not reflect the current priority stack."
		if err := m.reconcileComposedCommands(cmdNames); err != nil {
			warnReconcile(msg, err)
		} else if err := m.reconcileSkills(cmdNames); err != nil {
			warnReconcile(msg, err)
		}
	}

	return manifest, nil
}

// InstallFromZip installs a preset from a ZIP file. Ports
// PresetManager.install_from_zip.
func (m *PresetManager) InstallFromZip(zipPath, speckitVersion string, priority int) (*PresetManifest, error) {
	if priority < 1 {
		return nil, newPresetValidationError("Priority must be a positive integer (1 or higher)")
	}

	tmpDir, err := os.MkdirTemp("", "speckit-preset-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	if err := extractZipSafe(zipPath, tmpDir); err != nil {
		return nil, err
	}

	packDir := tmpDir
	manifestPath := filepath.Join(packDir, "preset.yml")
	if !pathExists(manifestPath) {
		var subdirs []string
		if entries, err := os.ReadDir(tmpDir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					subdirs = append(subdirs, filepath.Join(tmpDir, e.Name()))
				}
			}
		}
		if len(subdirs) == 1 {
			packDir = subdirs[0]
			manifestPath = filepath.Join(packDir, "preset.yml")
		}
	}

	if !pathExists(manifestPath) {
		return nil, newPresetValidationError("No preset.yml found in ZIP file")
	}

	return m.InstallFromDirectory(packDir, speckitVersion, priority)
}

// Remove removes an installed preset. Ports PresetManager.remove.
func (m *PresetManager) Remove(packID string) (bool, error) {
	if !m.registry.isInstalled(packID) {
		return false, nil
	}

	metadata := m.registry.get(packID)
	registeredSkills := metaRegisteredSkills(metadata)
	registeredCommands := metaRegisteredCommands(metadata)
	packDir := filepath.Join(m.presetsDir, packID)

	removedCmdNames := map[string]bool{}
	for _, names := range registeredCommands {
		for _, n := range names {
			removedCmdNames[n] = true
		}
	}
	manifestPath := filepath.Join(packDir, "preset.yml")
	if pathExists(manifestPath) {
		if manifest, err := NewPresetManifest(manifestPath); err == nil {
			for _, tmpl := range manifest.Templates() {
				if asString(tmpl["type"]) == "command" {
					for _, alias := range stringListField(tmpl, "aliases") {
						removedCmdNames[alias] = true
					}
				}
			}
		}
	}

	if len(registeredSkills) > 0 {
		m.unregisterSkills(registeredSkills, packDir)
		// Skill-based agents were restored above; drop them from the command
		// unregistration set.
		filtered := map[string][]string{}
		for agent, names := range registeredCommands {
			if agentExtension(agent) != "/SKILL.md" {
				filtered[agent] = names
			}
		}
		registeredCommands = filtered
	}

	if len(registeredCommands) > 0 {
		m.unregisterCommands(registeredCommands)
	}

	if pathExists(packDir) {
		_ = os.RemoveAll(packDir)
	}

	_ = m.registry.remove(packID)

	if len(removedCmdNames) > 0 {
		names := sortedKeys(removedCmdNames)
		msg := "Post-removal reconciliation failed for " + packID + ": %v. " +
			"Agent command files may be stale; reinstall affected presets or run 'specify preset add' to refresh."
		if err := m.reconcileComposedCommands(names); err != nil {
			warnReconcile(msg, err)
		} else if err := m.reconcileSkills(names); err != nil {
			warnReconcile(msg, err)
		}
	}

	return true, nil
}

// warnReconcile emits a reconciliation warning (mirrors Python's warnings.warn).
func warnReconcile(format string, err error) {
	fmt.Fprintf(os.Stderr, format+"\n", err)
}

// ListInstalled lists all installed presets with metadata. Ports
// PresetManager.list_installed.
func (m *PresetManager) ListInstalled() []map[string]any {
	var result []map[string]any
	for _, e := range m.registry.list() {
		metadata := e.Meta
		packDir := filepath.Join(m.presetsDir, e.ID)
		manifestPath := filepath.Join(packDir, "preset.yml")

		manifest, err := NewPresetManifest(manifestPath)
		if err != nil {
			result = append(result, map[string]any{
				"id":             e.ID,
				"name":           e.ID,
				"version":        metaGetOr(metadata, "version", "unknown"),
				"description":    "⚠️ Corrupted preset",
				"enabled":        false,
				"installed_at":   metaGet(metadata, "installed_at"),
				"template_count": 0,
				"tags":           []any{},
				"priority":       normalizePriorityDefault(metaGet(metadata, "priority")),
			})
			continue
		}
		result = append(result, map[string]any{
			"id":             e.ID,
			"name":           manifest.Name(),
			"version":        metaGetOr(metadata, "version", manifest.Version()),
			"description":    manifest.Description(),
			"enabled":        metaGetOrBool(metadata, "enabled", true),
			"installed_at":   metaGet(metadata, "installed_at"),
			"template_count": len(manifest.Templates()),
			"tags":           manifest.Tags(),
			"priority":       normalizePriorityDefault(metaGet(metadata, "priority")),
		})
	}
	return result
}

// GetPack returns the manifest for an installed preset, or nil if not installed
// or corrupted. Ports PresetManager.get_pack.
func (m *PresetManager) GetPack(packID string) *PresetManifest {
	if !m.registry.isInstalled(packID) {
		return nil
	}
	manifestPath := filepath.Join(m.presetsDir, packID, "preset.yml")
	manifest, err := NewPresetManifest(manifestPath)
	if err != nil {
		return nil
	}
	return manifest
}

// ---------------------------------------------------------------------------
// command registration
// ---------------------------------------------------------------------------

// registerCommands ports PresetManager._register_commands.
func (m *PresetManager) registerCommands(manifest *PresetManifest, presetDir string) (map[string][]string, error) {
	var commandTemplates []map[string]any
	for _, t := range manifest.Templates() {
		if asString(t["type"]) == "command" {
			commandTemplates = append(commandTemplates, t)
		}
	}
	if len(commandTemplates) == 0 {
		return map[string][]string{}, nil
	}

	extensionsDir := filepath.Join(m.projectRoot, ".specify", "extensions")
	var filtered []map[string]any
	for _, cmd := range commandTemplates {
		parts := strings.Split(asString(cmd["name"]), ".")
		if len(parts) >= 3 && parts[0] == "speckit" {
			if !isDir(filepath.Join(extensionsDir, parts[1])) {
				continue
			}
		}
		filtered = append(filtered, cmd)
	}
	if len(filtered) == 0 {
		return map[string][]string{}, nil
	}

	resolver := NewPresetResolver(m.projectRoot)
	composedDir := ""
	var commandsToRegister []registrar.CommandInfo
	for _, cmd := range filtered {
		strategy := tmplStrategy(cmd)
		if strategy != "replace" {
			layers := resolver.collectAllLayers(asString(cmd["name"]), "command")
			topLayerIsOurs := len(layers) > 0 && layers[0].ref.isRelativeTo(presetDir)
			if topLayerIsOurs {
				composed, found, err := resolver.resolveContent(asString(cmd["name"]), "command")
				if err != nil {
					return nil, err
				}
				if found {
					if composedDir == "" {
						composedDir = filepath.Join(presetDir, ".composed")
						if err := os.MkdirAll(composedDir, 0o755); err != nil {
							return nil, err
						}
					}
					composedFile := filepath.Join(composedDir, asString(cmd["name"])+".md")
					if err := os.WriteFile(composedFile, []byte(composed), 0o644); err != nil {
						return nil, err
					}
					commandsToRegister = append(commandsToRegister, cmdInfo(cmd, ".composed/"+asString(cmd["name"])+".md"))
				} else {
					return nil, newPresetValidationError(fmt.Sprintf(
						"Command '%s' uses '%s' strategy but no base command layer exists to compose onto. "+
							"Ensure a lower-priority preset, extension, or core command provides this command "+
							"before using composition strategies.", asString(cmd["name"]), strategy))
				}
			} else {
				commandsToRegister = append(commandsToRegister, cmdInfo(cmd, ""))
			}
		} else {
			commandsToRegister = append(commandsToRegister, cmdInfo(cmd, ""))
		}
	}

	reg := registrar.NewCommandRegistrar()
	result, err := reg.RegisterCommandsForAllAgents(commandsToRegister, manifest.ID(), presetDir, m.projectRoot, nil, false, false)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// unregisterCommands ports PresetManager._unregister_commands.
func (m *PresetManager) unregisterCommands(registeredCommands map[string][]string) {
	reg := registrar.NewCommandRegistrar()
	_ = reg.UnregisterCommands(registeredCommands, m.projectRoot)
}

// cmdInfo builds a registrar.CommandInfo from a template map, optionally
// overriding the file path.
func cmdInfo(cmd map[string]any, fileOverride string) registrar.CommandInfo {
	file := asString(cmd["file"])
	if fileOverride != "" {
		file = fileOverride
	}
	return registrar.CommandInfo{
		Name:    asString(cmd["name"]),
		File:    file,
		Aliases: stringListField(cmd, "aliases"),
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// agentOrder returns the AGENT_CONFIGS agent names in registry order (skipping
// the generic integration, matching buildAgentConfigs).
func agentOrder() []string {
	var order []string
	for _, meta := range agents.Registry() {
		if meta.Key == "generic" {
			continue
		}
		order = append(order, meta.Key)
	}
	return order
}

// agentExtension returns an agent's registrar "extension" value (e.g.
// "/SKILL.md"), or "" if unknown.
func agentExtension(agentName string) string {
	for _, meta := range agents.Registry() {
		if meta.Key == agentName {
			return meta.Registrar.Extension
		}
	}
	return ""
}

// agentInvokeSeparator returns an agent's invoke separator (default ".").
func agentInvokeSeparator(agentName string) string {
	for _, meta := range agents.Registry() {
		if meta.Key == agentName {
			if meta.InvokeSeparator != "" {
				return meta.InvokeSeparator
			}
			return "."
		}
	}
	return "."
}

// orderedFromAgentMap converts a registrar result (agent → command names) into
// an ordered object keyed in AGENT_CONFIGS order, matching Python's dict order.
func orderedFromAgentMap(mp map[string][]string) *orderedObject {
	o := newOrderedObject()
	for _, agent := range agentOrder() {
		if names, ok := mp[agent]; ok {
			o.Set(agent, stringsToAnyList(names))
		}
	}
	return o
}

func stringsToAnyList(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// wrapOrdered builds a single-key ordered update object.
func wrapOrdered(key string, value any) *orderedObject {
	o := newOrderedObject()
	o.Set(key, value)
	return o
}

// metaRegisteredSkills extracts registered_skills as a []string.
func metaRegisteredSkills(meta *orderedObject) []string {
	if meta == nil {
		return nil
	}
	list, ok := meta.GetOr("registered_skills", nil).([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// metaRegisteredCommands extracts registered_commands as agent → command names.
func metaRegisteredCommands(meta *orderedObject) map[string][]string {
	out := map[string][]string{}
	if meta == nil {
		return out
	}
	obj, ok := meta.GetOr("registered_commands", nil).(*orderedObject)
	if !ok {
		return out
	}
	for _, agent := range obj.Keys() {
		list, ok := obj.GetOr(agent, nil).([]any)
		if !ok {
			continue
		}
		var names []string
		for _, v := range list {
			if s, ok := v.(string); ok {
				names = append(names, s)
			}
		}
		out[agent] = names
	}
	return out
}

func metaGet(meta *orderedObject, key string) any {
	if meta == nil {
		return nil
	}
	return meta.GetOr(key, nil)
}

func metaGetOr(meta *orderedObject, key string, def any) any {
	if meta == nil {
		return def
	}
	return meta.GetOr(key, def)
}

func metaGetOrBool(meta *orderedObject, key string, def bool) any {
	if meta == nil {
		return def
	}
	if v, ok := meta.Get(key); ok {
		return v
	}
	return def
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// copyTree recursively copies src to dst (mirrors shutil.copytree; dst must not
// exist).
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyTree(s, d); err != nil {
				return err
			}
		} else {
			if err := copyFile(s, d); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// extractZipSafe extracts a ZIP to dest, rejecting path-traversal members with a
// PresetValidationError (ports the namelist safety loop + extractall).
func extractZipSafe(zipPath, dest string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	// Safety pass over all members first (matches Python's namelist loop).
	for _, f := range zr.File {
		target := filepath.Join(dest, f.Name)
		if !pathIsRelativeTo(target, dest) {
			return newPresetValidationError(fmt.Sprintf(
				"Unsafe path in ZIP archive: %s (potential path traversal)", f.Name))
		}
	}

	for _, f := range zr.File {
		target := filepath.Join(dest, f.Name)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			rc.Close()
			out.Close()
			return err
		}
		rc.Close()
		out.Close()
	}
	return nil
}
