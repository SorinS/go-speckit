package extensions

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
)

// ExtensionManager manages extension lifecycle: installation, removal, updates.
// Ports the Python ExtensionManager.
type ExtensionManager struct {
	projectRoot   string
	extensionsDir string
	registry      *ExtensionRegistry
}

// NewExtensionManager initializes the manager for a project root. Ports
// ExtensionManager.__init__.
func NewExtensionManager(projectRoot string) *ExtensionManager {
	extensionsDir := filepath.Join(projectRoot, ".specify", "extensions")
	return &ExtensionManager{
		projectRoot:   projectRoot,
		extensionsDir: extensionsDir,
		registry:      NewExtensionRegistry(extensionsDir),
	}
}

// Registry exposes the underlying registry (read/query access for the CLI).
func (m *ExtensionManager) Registry() *ExtensionRegistry { return m.registry }

// contextNoteFor builds the extension context comment injected into rendered
// command files.
func contextNoteFor(id string) string {
	return "\n<!-- Extension: " + id + " -->\n<!-- Config: .specify/extensions/" + id + "/ -->\n"
}

// manifestCommandInfos converts manifest command dicts to registrar.CommandInfo.
func manifestCommandInfos(manifest *ExtensionManifest) []registrar.CommandInfo {
	cmds := manifest.Commands()
	out := make([]registrar.CommandInfo, 0, len(cmds))
	for _, c := range cmds {
		name, _ := c["name"].(string)
		file, _ := c["file"].(string)
		out = append(out, registrar.CommandInfo{Name: name, File: file, Aliases: stringListOf(c["aliases"])})
	}
	return out
}

// collectManifestCommandNames collects command/alias names declared by a
// manifest, performing install-time constraint validation. Ports
// ExtensionManager._collect_manifest_command_names.
func collectManifestCommandNames(manifest *ExtensionManifest) (map[string]string, error) {
	if coreCommandNames[manifest.ID()] {
		return nil, NewValidationError(fmt.Sprintf(
			"Extension ID '%s' conflicts with core command namespace '%s'", manifest.ID(), manifest.ID()))
	}

	declaredNames := map[string]string{}

	for _, cmd := range manifest.Commands() {
		primaryName, _ := cmd["name"].(string)
		aliases := stringListOf(cmd["aliases"])
		if aliasesRaw, ok := cmd["aliases"]; ok && aliasesRaw != nil {
			if _, isList := aliasesRaw.([]any); !isList {
				return nil, NewValidationError(fmt.Sprintf("Aliases for command '%s' must be a list", primaryName))
			}
		}

		type kn struct {
			kind string
			name string
		}
		items := []kn{{"command", primaryName}}
		for _, a := range aliases {
			items = append(items, kn{"alias", a})
		}

		for _, it := range items {
			if it.kind == "command" {
				mtch := extensionCommandNamePattern.FindStringSubmatch(it.name)
				if mtch == nil {
					return nil, NewValidationError(fmt.Sprintf(
						"Invalid command '%s': must follow pattern 'speckit.{extension}.{command}'", it.name))
				}
				namespace := mtch[1]
				if namespace != manifest.ID() {
					return nil, NewValidationError(fmt.Sprintf(
						"Command '%s' must use extension namespace '%s'", it.name, manifest.ID()))
				}
				if coreCommandNames[namespace] {
					return nil, NewValidationError(fmt.Sprintf(
						"Command '%s' conflicts with core command namespace '%s'", it.name, namespace))
				}
			}
			if _, dup := declaredNames[it.name]; dup {
				return nil, NewValidationError(fmt.Sprintf(
					"Duplicate command or alias '%s' in extension manifest", it.name))
			}
			declaredNames[it.name] = it.kind
		}
	}

	return declaredNames, nil
}

// getInstalledCommandNameMap returns registered command and alias names for
// installed extensions. Ports ExtensionManager._get_installed_command_name_map.
func (m *ExtensionManager) getInstalledCommandNameMap(excludeExtensionID string) map[string]string {
	installedNames := map[string]string{}
	for _, extID := range m.registry.Keys() {
		if extID == excludeExtensionID {
			continue
		}
		manifest := m.GetExtension(extID)
		if manifest == nil {
			continue
		}
		for _, cmd := range manifest.Commands() {
			if cmdName, ok := cmd["name"].(string); ok {
				if _, exists := installedNames[cmdName]; !exists {
					installedNames[cmdName] = extID
				}
			}
			for _, alias := range stringListOf(cmd["aliases"]) {
				if _, exists := installedNames[alias]; !exists {
					installedNames[alias] = extID
				}
			}
		}
	}
	return installedNames
}

// validateInstallConflicts rejects installs that would shadow core or installed
// extension commands. Ports ExtensionManager._validate_install_conflicts.
func (m *ExtensionManager) validateInstallConflicts(manifest *ExtensionManifest) error {
	declaredNames, err := collectManifestCommandNames(manifest)
	if err != nil {
		return err
	}
	installedNames := m.getInstalledCommandNameMap(manifest.ID())

	names := make([]string, 0, len(declaredNames))
	for n := range declaredNames {
		names = append(names, n)
	}
	sort.Strings(names)

	collisions := []string{}
	for _, name := range names {
		if owner, ok := installedNames[name]; ok {
			collisions = append(collisions, fmt.Sprintf("%s (already provided by extension '%s')", name, owner))
		}
	}
	if len(collisions) > 0 {
		return NewValidationError("Extension commands conflict with installed extensions:\n- " + strings.Join(collisions, "\n- "))
	}
	return nil
}

// CheckCompatibility checks whether an extension is compatible with the current
// spec-kit version. Ports ExtensionManager.check_compatibility.
func (m *ExtensionManager) CheckCompatibility(manifest *ExtensionManifest, speckitVersion string) error {
	required := manifest.RequiresSpeckitVersion()
	if !isValidSpecifierSet(required) {
		return NewCompatibilityError("Invalid version specifier: " + required)
	}
	if !util.VersionSatisfies(speckitVersion, required) {
		return NewCompatibilityError(fmt.Sprintf(
			"Extension requires spec-kit %s, but %s is installed.\nUpgrade spec-kit with: %s",
			required, speckitVersion, REINSTALL_COMMAND))
	}
	return nil
}

// InstallFromDirectory installs an extension from a local directory. Ports
// ExtensionManager.install_from_directory.
func (m *ExtensionManager) InstallFromDirectory(
	sourceDir, speckitVersion string,
	registerCommands bool,
	priority int,
	linkCommands, force bool,
) (*ExtensionManifest, error) {
	if priority < 1 {
		return nil, NewValidationError("Priority must be a positive integer (1 or higher)")
	}

	manifestPath := filepath.Join(sourceDir, "extension.yml")
	manifest, err := NewExtensionManifest(manifestPath)
	if err != nil {
		return nil, err
	}

	if err := m.CheckCompatibility(manifest, speckitVersion); err != nil {
		return nil, err
	}

	if m.registry.IsInstalled(manifest.ID()) && !force {
		return nil, NewExtensionError(fmt.Sprintf(
			"Extension '%s' is already installed. Use 'specify extension remove %s' first, or retry with --force to overwrite.",
			manifest.ID(), manifest.ID()))
	}

	if err := m.validateInstallConflicts(manifest); err != nil {
		return nil, err
	}

	destDir := filepath.Join(m.extensionsDir, manifest.ID())
	if resolvePath(sourceDir) == resolvePath(destDir) {
		return nil, NewValidationError(fmt.Sprintf(
			"Source path is the install destination for '%s' (%s). Refusing to proceed to avoid deleting the extension. Install from a copy in a different location instead.",
			manifest.ID(), destDir))
	}

	didRemove := false
	if force && m.registry.IsInstalled(manifest.ID()) {
		backupConfigDir := filepath.Join(m.extensionsDir, ".backup", manifest.ID())
		removeBackupDir(backupConfigDir)
		didRemove, _ = m.Remove(manifest.ID(), false)
	}

	if pathExists(destDir) {
		if err := os.RemoveAll(destDir); err != nil {
			return nil, err
		}
	}

	ignoreFn, err := loadExtensionIgnore(sourceDir)
	if err != nil {
		return nil, err
	}
	if err := copyTree(sourceDir, destDir, ignoreFn); err != nil {
		return nil, err
	}

	registeredCommands := map[string][]string{}
	if registerCommands {
		reg := registrar.NewCommandRegistrar()
		note := contextNoteFor(manifest.ID())
		registeredCommands, err = reg.RegisterCommandsForAllAgents(
			manifestCommandInfos(manifest), manifest.ID(), destDir, m.projectRoot, &note, linkCommands, true)
		if err != nil {
			return nil, err
		}
	}

	registeredSkills := m.registerExtensionSkills(manifest, destDir, linkCommands)

	hookExecutor := NewHookExecutor(m.projectRoot)
	if err := hookExecutor.RegisterHooks(manifest); err != nil {
		return nil, err
	}

	if didRemove {
		m.restoreConfigBackup(manifest.ID(), destDir)
	}

	hash, _ := manifest.GetHash()
	md := NewOrderedJSON()
	md.Set("version", manifest.Version())
	md.Set("source", "local")
	md.Set("manifest_hash", hash)
	md.Set("enabled", true)
	md.Set("priority", priority)
	md.Set("registered_commands", registeredCommandsToOJ(registeredCommands))
	md.Set("registered_skills", stringsToAnyList(registeredSkills))
	if err := m.registry.Add(manifest.ID(), md); err != nil {
		return nil, err
	}

	return manifest, nil
}

// removeBackupDir clears a stale per-extension backup directory before a forced
// reinstall, matching the symlink/dir/file handling in install_from_directory.
func removeBackupDir(backupConfigDir string) {
	if isSymlink(backupConfigDir) {
		_ = os.Remove(backupConfigDir)
	} else if isDir(backupConfigDir) {
		_ = os.RemoveAll(backupConfigDir)
	} else if lexistsPath(backupConfigDir) {
		_ = os.Remove(backupConfigDir)
	}
}

// restoreConfigBackup restores *-config.yml files from a force-remove backup.
func (m *ExtensionManager) restoreConfigBackup(extensionID, destDir string) {
	backupConfigDir := filepath.Join(m.extensionsDir, ".backup", extensionID)
	if isSymlink(backupConfigDir) {
		_ = os.Remove(backupConfigDir)
		return
	}
	if isDir(backupConfigDir) {
		entries, _ := os.ReadDir(backupConfigDir)
		for _, e := range entries {
			name := e.Name()
			full := filepath.Join(backupConfigDir, name)
			if isRegularFile(full) && !isSymlink(full) &&
				(strings.HasSuffix(name, "-config.yml") || strings.HasSuffix(name, "-config.local.yml")) {
				_ = copyFile(full, filepath.Join(destDir, name))
			}
		}
		_ = os.RemoveAll(backupConfigDir)
		return
	}
	if lexistsPath(backupConfigDir) {
		_ = os.Remove(backupConfigDir)
	}
}

// InstallFromZip installs an extension from a ZIP file. Ports
// ExtensionManager.install_from_zip.
func (m *ExtensionManager) InstallFromZip(zipPath, speckitVersion string, priority int, force bool) (*ExtensionManifest, error) {
	if priority < 1 {
		return nil, NewValidationError("Priority must be a positive integer (1 or higher)")
	}

	tmpDir, err := os.MkdirTemp("", "speckit-ext-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	if err := extractZipSafely(zipPath, tmpDir); err != nil {
		return nil, err
	}

	extensionDir := tmpDir
	manifestPath := filepath.Join(extensionDir, "extension.yml")
	if !pathExists(manifestPath) {
		entries, _ := os.ReadDir(tmpDir)
		subdirs := []string{}
		for _, e := range entries {
			if e.IsDir() {
				subdirs = append(subdirs, e.Name())
			}
		}
		if len(subdirs) == 1 {
			extensionDir = filepath.Join(tmpDir, subdirs[0])
			manifestPath = filepath.Join(extensionDir, "extension.yml")
		}
	}
	if !pathExists(manifestPath) {
		return nil, NewValidationError("No extension.yml found in ZIP file")
	}

	return m.InstallFromDirectory(extensionDir, speckitVersion, true, priority, false, force)
}

// extractZipSafely extracts a ZIP archive, rejecting Zip Slip paths, matching
// the validation-then-extract flow in install_from_zip.
func extractZipSafely(zipPath, dest string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	destResolved := resolvePath(dest)
	// Validate all paths first.
	for _, f := range zr.File {
		memberPath := resolvePath(filepath.Join(dest, f.Name))
		if !isRelativeToLexical(memberPath, destResolved) {
			return NewValidationError(fmt.Sprintf("Unsafe path in ZIP archive: %s (potential path traversal)", f.Name))
		}
	}
	// Extract.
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
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode().Perm())
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			rc.Close()
			return err
		}
		out.Close()
		rc.Close()
	}
	return nil
}

// Remove removes an installed extension. Ports ExtensionManager.remove.
func (m *ExtensionManager) Remove(extensionID string, keepConfig bool) (bool, error) {
	if !m.registry.IsInstalled(extensionID) {
		return false, nil
	}

	metadata := m.registry.Get(extensionID)
	var registeredCommands map[string][]string
	var registeredSkills []string
	if metadata != nil {
		registeredCommands = ojToRegisteredCommands(metadata.GetOr("registered_commands", nil))
		registeredSkills = validNameList(metadata.GetOr("registered_skills", nil))
	}

	extensionDir := filepath.Join(m.extensionsDir, extensionID)

	if len(registeredCommands) > 0 {
		reg := registrar.NewCommandRegistrar()
		if err := reg.UnregisterCommands(registeredCommands, m.projectRoot); err != nil {
			return false, err
		}
	}

	m.unregisterExtensionSkills(registeredSkills, extensionID, "")

	if keepConfig {
		if pathExists(extensionDir) {
			entries, _ := os.ReadDir(extensionDir)
			for _, child := range entries {
				name := child.Name()
				full := filepath.Join(extensionDir, name)
				if isRegularFile(full) && (strings.HasSuffix(name, "-config.yml") || strings.HasSuffix(name, "-config.local.yml")) {
					continue
				}
				if isDir(full) {
					_ = os.RemoveAll(full)
				} else {
					_ = os.Remove(full)
				}
			}
		}
	} else {
		if pathExists(extensionDir) {
			backupDir := filepath.Join(m.extensionsDir, ".backup", extensionID)
			_ = os.MkdirAll(backupDir, 0o755)
			configFiles, _ := filepath.Glob(filepath.Join(extensionDir, "*-config.yml"))
			localConfigFiles, _ := filepath.Glob(filepath.Join(extensionDir, "*-config.local.yml"))
			for _, cf := range append(configFiles, localConfigFiles...) {
				_ = copyFile(cf, filepath.Join(backupDir, filepath.Base(cf)))
			}
			_ = os.RemoveAll(extensionDir)
		}
	}

	hookExecutor := NewHookExecutor(m.projectRoot)
	if err := hookExecutor.UnregisterHooks(extensionID); err != nil {
		return false, err
	}

	if err := m.registry.Remove(extensionID); err != nil {
		return false, err
	}

	return true, nil
}

// validNameList returns the string entries of a registry list value. Ports
// ExtensionManager._valid_name_list.
func validNameList(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// UnregisterAgentArtifacts removes extension files registered for a specific
// agent. Ports ExtensionManager.unregister_agent_artifacts.
func (m *ExtensionManager) UnregisterAgentArtifacts(agentName string) {
	if agentName == "" {
		return
	}
	reg := registrar.NewCommandRegistrar()
	if agents.Get(agentName) == nil {
		return
	}
	agentSkillsDir := filepath.Join(m.projectRoot, agents.SkillsDir(agentName))

	for _, entry := range m.registry.List() {
		updates := NewOrderedJSON()

		registeredCommands, isOJ := entry.Meta.GetOr("registered_commands", nil).(*OrderedJSON)
		if isOJ && registeredCommands.Has(agentName) {
			commandNames := validNameList(registeredCommands.GetOr(agentName, nil))
			if len(commandNames) > 0 {
				_ = reg.UnregisterCommands(map[string][]string{agentName: commandNames}, m.projectRoot)
			}
			newRegistered := deepCopyOJ(registeredCommands).(*OrderedJSON)
			newRegistered.Delete(agentName)
			updates.Set("registered_commands", newRegistered)
		}

		registeredSkills := validNameList(entry.Meta.GetOr("registered_skills", nil))
		if len(registeredSkills) > 0 {
			skillsDir := ""
			if isDir(agentSkillsDir) {
				skillsDir = agentSkillsDir
			}
			m.unregisterExtensionSkills(registeredSkills, entry.ID, skillsDir)

			if skillsDir != "" {
				remaining := []string{}
				for _, sn := range registeredSkills {
					if isDir(filepath.Join(skillsDir, sn)) {
						remaining = append(remaining, sn)
					}
				}
				if !reflect.DeepEqual(remaining, registeredSkills) {
					updates.Set("registered_skills", stringsToAnyList(remaining))
				}
			}
		}

		if updates.Len() > 0 {
			_ = m.registry.Update(entry.ID, updates)
		}
	}
}

// RegisterEnabledExtensionsForAgent registers installed, enabled extensions for
// agentName. Ports ExtensionManager.register_enabled_extensions_for_agent.
func (m *ExtensionManager) RegisterEnabledExtensionsForAgent(agentName string) {
	if agentName == "" {
		return
	}
	reg := registrar.NewCommandRegistrar()
	agentMeta := agents.Get(agentName)
	initOptions := initoptions.LoadInitOptions(m.projectRoot)
	if initOptions == nil {
		initOptions = map[string]any{}
	}
	activeAgent, _ := initOptions["ai"].(string)
	aiSkillsEnabled := initoptions.IsAISkillsEnabled(initOptions)
	skillsModeActive := activeAgent == agentName && aiSkillsEnabled &&
		agentMeta != nil && agentMeta.Registrar.Extension != "/SKILL.md"

	for _, entry := range m.registry.List() {
		if !getBoolOr(entry.Meta.asStringMapView(), "enabled", true) {
			continue
		}
		manifest := m.GetExtension(entry.ID)
		if manifest == nil {
			continue
		}
		extDir := filepath.Join(m.extensionsDir, entry.ID)
		updates := NewOrderedJSON()

		if agentMeta != nil && !skillsModeActive {
			note := contextNoteFor(manifest.ID())
			registered, err := reg.RegisterCommands(agentName, manifestCommandInfos(manifest), manifest.ID(), extDir, m.projectRoot, &note, "", false)
			if err != nil {
				printCLIWarning("register extension artifacts for", "extension", entry.ID, err,
					"Continuing with the remaining extensions.")
				continue
			}
			registeredCommands, _ := entry.Meta.GetOr("registered_commands", nil).(*OrderedJSON)
			if registeredCommands == nil {
				registeredCommands = NewOrderedJSON()
			}
			newRegistered := deepCopyOJ(registeredCommands).(*OrderedJSON)
			if len(registered) > 0 {
				newRegistered.Set(agentName, stringsToAnyList(registered))
			} else {
				newRegistered.Delete(agentName)
			}
			if !reflect.DeepEqual(newRegistered.asStringMapView(), registeredCommands.asStringMapView()) {
				updates.Set("registered_commands", newRegistered)
			}
		}

		if agentName == activeAgent {
			registeredSkills := m.registerExtensionSkills(manifest, extDir, false)
			if len(registeredSkills) > 0 {
				existing := validNameList(entry.Meta.GetOr("registered_skills", nil))
				merged := dedupeStrings(append(existing, registeredSkills...))
				updates.Set("registered_skills", stringsToAnyList(merged))
			}
		}

		if updates.Len() > 0 {
			_ = m.registry.Update(entry.ID, updates)
		}
	}
}

// ListInstalled lists all installed extensions with metadata. Ports
// ExtensionManager.list_installed.
func (m *ExtensionManager) ListInstalled() []map[string]any {
	result := []map[string]any{}
	for _, entry := range m.registry.List() {
		meta := entry.Meta.asStringMapView()
		extDir := filepath.Join(m.extensionsDir, entry.ID)
		manifestPath := filepath.Join(extDir, "extension.yml")

		manifest, err := NewExtensionManifest(manifestPath)
		if err != nil {
			result = append(result, map[string]any{
				"id":            entry.ID,
				"name":          entry.ID,
				"version":       getOr(meta, "version", "unknown"),
				"description":   "⚠️ Corrupted extension",
				"enabled":       false,
				"priority":      normalizePriority(getOr(meta, "priority", nil), DefaultHookPriority),
				"installed_at":  getOr(meta, "installed_at", nil),
				"command_count": 0,
				"hook_count":    0,
			})
			continue
		}
		result = append(result, map[string]any{
			"id":            entry.ID,
			"name":          manifest.Name(),
			"version":       getOr(meta, "version", "unknown"),
			"description":   manifest.Description(),
			"enabled":       getBoolOr(meta, "enabled", true),
			"priority":      normalizePriority(getOr(meta, "priority", nil), DefaultHookPriority),
			"installed_at":  getOr(meta, "installed_at", nil),
			"command_count": len(manifest.Commands()),
			"hook_count":    len(manifest.Hooks()),
		})
	}
	return result
}

// GetExtension returns the manifest for an installed extension, or nil. Ports
// ExtensionManager.get_extension.
func (m *ExtensionManager) GetExtension(extensionID string) *ExtensionManifest {
	if !m.registry.IsInstalled(extensionID) {
		return nil
	}
	manifestPath := filepath.Join(m.extensionsDir, extensionID, "extension.yml")
	manifest, err := NewExtensionManifest(manifestPath)
	if err != nil {
		return nil
	}
	return manifest
}

// ---------------------------------------------------------------------------
// registry value conversion helpers
// ---------------------------------------------------------------------------

// registeredCommandsToOJ converts a registrar result map to an ordered JSON map
// (agent name → list of command names), with agent keys sorted for a
// deterministic registry file.
func registeredCommandsToOJ(m map[string][]string) *OrderedJSON {
	oj := NewOrderedJSON()
	agentsList := make([]string, 0, len(m))
	for k := range m {
		agentsList = append(agentsList, k)
	}
	sort.Strings(agentsList)
	for _, k := range agentsList {
		oj.Set(k, stringsToAnyList(m[k]))
	}
	return oj
}

// ojToRegisteredCommands converts a stored registered_commands OrderedJSON back to the
// registrar map form, ignoring corrupted entries.
func ojToRegisteredCommands(v any) map[string][]string {
	oj, ok := v.(*OrderedJSON)
	if !ok {
		return map[string][]string{}
	}
	out := map[string][]string{}
	for _, agent := range oj.Keys() {
		val, _ := oj.Get(agent)
		out[agent] = validNameList(val)
	}
	return out
}

func stringsToAnyList(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// dedupeStrings preserves first-seen order, mirroring dict.fromkeys(...).
func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
