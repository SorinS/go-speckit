package presets

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
)

// skillDescriptions ports the SKILL_DESCRIPTIONS table from specify_cli.__init__.
// DEVIATION: the canonical table lives in the top-level package (Go: internal/cli),
// which presets cannot import without an import cycle, so it is duplicated here.
var skillDescriptions = map[string]string{
	"specify":       "Create or update feature specifications from natural language descriptions.",
	"plan":          "Generate technical implementation plans from feature specifications.",
	"tasks":         "Break down implementation plans into actionable task lists.",
	"implement":     "Execute all tasks from the task breakdown to build the feature.",
	"converge":      "Assess the codebase against spec.md, plan.md, and tasks.md and append remaining work as new tasks.",
	"analyze":       "Perform cross-artifact consistency analysis across spec.md, plan.md, and tasks.md.",
	"clarify":       "Structured clarification workflow for underspecified requirements.",
	"constitution":  "Create or update project governing principles and development guidelines.",
	"checklist":     "Generate custom quality checklists for validating requirements completeness and clarity.",
	"taskstoissues": "Convert tasks from tasks.md into GitHub issues.",
}

func skillDescriptionOr(shortName, def string) string {
	if d, ok := skillDescriptions[shortName]; ok {
		return d
	}
	return def
}

// getSkillsDir ports PresetManager._get_skills_dir. Returns "" for the Python
// None (no active skills directory).
func (m *PresetManager) getSkillsDir() string {
	if registrar.ResolveActiveSkillsDir == nil {
		return ""
	}
	dir, ok, err := registrar.ResolveActiveSkillsDir(m.projectRoot)
	if err != nil {
		console.Printf("[yellow]Warning:[/yellow] Failed to resolve skills directory: %v\n", err)
		console.Printf("[dim]Continuing without skill registration.[/dim]\n")
		return ""
	}
	if !ok {
		return ""
	}
	return dir
}

// skillNamesForCommand ports PresetManager._skill_names_for_command.
func skillNamesForCommand(cmdName string) (modern, legacy string) {
	raw := cmdName
	if strings.HasPrefix(raw, "speckit.") {
		raw = raw[len("speckit."):]
	}
	modern = "speckit-" + strings.ReplaceAll(raw, ".", "-")
	legacy = "speckit." + raw
	return modern, legacy
}

// skillTitleFromCommand ports PresetManager._skill_title_from_command.
func skillTitleFromCommand(cmdName string) string {
	title := cmdName
	if strings.HasPrefix(title, "speckit.") {
		title = title[len("speckit."):]
	}
	title = strings.ReplaceAll(title, ".", " ")
	title = strings.ReplaceAll(title, "-", " ")
	return pythonTitle(title)
}

// pythonTitle mirrors str.title(): the first cased char of each run of cased
// characters is upper-cased and the rest lower-cased.
func pythonTitle(s string) string {
	var b strings.Builder
	prevCased := false
	for _, r := range s {
		cased := unicode.IsLetter(r)
		if cased {
			if prevCased {
				b.WriteRune(unicode.ToLower(r))
			} else {
				b.WriteRune(unicode.ToTitle(r))
			}
		} else {
			b.WriteRune(r)
		}
		prevCased = cased
	}
	return b.String()
}

// resolveSkillCommandRefs ports PresetManager._resolve_skill_command_refs.
func resolveSkillCommandRefs(body, selectedAI string) string {
	separator := agentInvokeSeparator(selectedAI)
	return integrations.ResolveCommandRefs(body, separator)
}

// omCopy mirrors Python dict(frontmatter): a shallow, order-preserving copy.
func omCopy(m *registrar.OrderedMap) *registrar.OrderedMap {
	nm := registrar.NewOrderedMap()
	for _, k := range m.Keys() {
		v, _ := m.Get(k)
		nm.Set(k, v)
	}
	return nm
}

// filterExtensionCommands drops command templates for extension commands whose
// extension is not installed (shared by _register_commands / _register_skills).
func (m *PresetManager) filterExtensionCommands(commands []map[string]any) []map[string]any {
	extensionsDir := filepath.Join(m.projectRoot, ".specify", "extensions")
	var filtered []map[string]any
	for _, cmd := range commands {
		parts := strings.Split(asString(cmd["name"]), ".")
		if len(parts) >= 3 && parts[0] == "speckit" {
			if !isDir(filepath.Join(extensionsDir, parts[1])) {
				continue
			}
		}
		filtered = append(filtered, cmd)
	}
	return filtered
}

// registerSkills ports PresetManager._register_skills. When cmdFilter is non-nil
// only commands whose name is in the set are processed (mirrors _FilteredManifest).
func (m *PresetManager) registerSkills(manifest *PresetManifest, presetDir string) ([]string, error) {
	return m.registerSkillsFiltered(manifest, presetDir, nil)
}

func (m *PresetManager) registerSkillsFiltered(manifest *PresetManifest, presetDir string, cmdFilter map[string]bool) ([]string, error) {
	var commandTemplates []map[string]any
	for _, t := range manifest.Templates() {
		if asString(t["type"]) != "command" {
			continue
		}
		if cmdFilter != nil && !cmdFilter[asString(t["name"])] {
			continue
		}
		commandTemplates = append(commandTemplates, t)
	}
	if len(commandTemplates) == 0 {
		return nil, nil
	}
	filtered := m.filterExtensionCommands(commandTemplates)
	if len(filtered) == 0 {
		return nil, nil
	}
	skillsDir := m.getSkillsDir()
	if skillsDir == "" {
		return nil, nil
	}

	initOpts := initoptions.LoadInitOptions(m.projectRoot)
	selectedAI, ok := initOpts["ai"].(string)
	if !ok {
		return nil, nil
	}
	aiSkillsEnabled := initoptions.IsAISkillsEnabled(initOpts)
	reg := registrar.NewCommandRegistrar()
	integration := integrations.For(selectedAI)
	createMissingSkills := aiSkillsEnabled && agentExtension(selectedAI) != "/SKILL.md"
	supportsArgumentHint := selectedAI == "claude"

	var written []string

	for _, cmdTmpl := range filtered {
		cmdName := asString(cmdTmpl["name"])
		sourceFile := filepath.Join(presetDir, asString(cmdTmpl["file"]))
		if !pathExists(sourceFile) {
			continue
		}
		composedFile := filepath.Join(presetDir, ".composed", cmdName+".md")
		if pathExists(composedFile) {
			sourceFile = composedFile
		}

		rawShort := cmdName
		if strings.HasPrefix(rawShort, "speckit.") {
			rawShort = rawShort[len("speckit."):]
		}
		shortName := strings.ReplaceAll(rawShort, ".", "-")
		skillName, legacySkillName := skillNamesForCommand(cmdName)
		skillTitle := skillTitleFromCommand(cmdName)

		var targetSkillNames []string
		if isDir(filepath.Join(skillsDir, skillName)) {
			targetSkillNames = append(targetSkillNames, skillName)
		}
		if legacySkillName != skillName && isDir(filepath.Join(skillsDir, legacySkillName)) {
			targetSkillNames = append(targetSkillNames, legacySkillName)
		}
		if len(targetSkillNames) == 0 && createMissingSkills {
			if !pathExists(filepath.Join(skillsDir, skillName)) {
				targetSkillNames = append(targetSkillNames, skillName)
			}
		}
		if len(targetSkillNames) == 0 {
			continue
		}

		content, err := os.ReadFile(sourceFile)
		if err != nil {
			return nil, err
		}
		frontmatter, body := parseFrontmatterOM(string(content))

		if frontmatter.GetOr("strategy", nil) == "wrap" {
			newBody, coreFrontmatter, _ := substituteCoreTemplateHook(body, cmdName, m.projectRoot, reg)
			body = newBody
			frontmatter = omCopy(frontmatter)
			for _, key := range []string{"scripts", "agent_scripts"} {
				if !frontmatter.Has(key) && coreFrontmatter != nil && coreFrontmatter.Has(key) {
					v, _ := coreFrontmatter.Get(key)
					frontmatter.Set(key, v)
				}
			}
		}

		originalDesc := asString(frontmatter.GetOr("description", ""))
		enhancedDesc := originalDesc
		if enhancedDesc == "" {
			enhancedDesc = skillDescriptionOr(shortName, "Spec-kit workflow command: "+shortName)
		}
		frontmatter = omCopy(frontmatter)
		frontmatter.Set("description", enhancedDesc)
		body = registrar.ResolveSkillPlaceholders(selectedAI, frontmatter, body, m.projectRoot)
		body = resolveSkillCommandRefs(body, selectedAI)

		for _, targetSkillName := range targetSkillNames {
			skillSubdir := filepath.Join(skillsDir, targetSkillName)
			if pathExists(skillSubdir) && !isDir(skillSubdir) {
				continue
			}
			if err := os.MkdirAll(skillSubdir, 0o755); err != nil {
				return nil, err
			}
			frontmatterData := registrar.BuildSkillFrontmatter(selectedAI, targetSkillName, enhancedDesc, "preset:"+manifest.ID())
			registrar.ApplyArgumentHint(frontmatter, frontmatterData, supportsArgumentHint)
			frontmatterText := util.DumpFrontmatter(frontmatterData)
			skillContent := "---\n" + frontmatterText + "\n---\n\n# Speckit " + skillTitle + " Skill\n\n" + body + "\n"
			if integration != nil {
				skillContent = integration.PostProcessSkillContent(skillContent)
			}
			if err := os.WriteFile(filepath.Join(skillSubdir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
				return nil, err
			}
			written = append(written, targetSkillName)
		}
	}

	return written, nil
}

// unregisterSkills ports PresetManager._unregister_skills.
func (m *PresetManager) unregisterSkills(skillNames []string, presetDir string) {
	_ = presetDir // preset_dir is unused by the Python body beyond the signature
	if len(skillNames) == 0 {
		return
	}
	skillsDir := m.getSkillsDir()
	if skillsDir == "" {
		return
	}

	coreTemplatesDir := filepath.Join(m.projectRoot, ".specify", "templates", "commands")
	initOpts := initoptions.LoadInitOptions(m.projectRoot)
	selectedAIVal := initOpts["ai"]
	selectedAI, selectedAIIsStr := selectedAIVal.(string)
	var integration integrations.Integration
	if selectedAIIsStr {
		integration = integrations.For(selectedAI)
	}
	supportsArgumentHint := selectedAIIsStr && selectedAI == "claude"
	restoreIndex := m.buildExtensionSkillRestoreIndex()

	for _, skillName := range skillNames {
		shortName := skillName
		if strings.HasPrefix(shortName, "speckit-") {
			shortName = shortName[len("speckit-"):]
		} else if strings.HasPrefix(shortName, "speckit.") {
			shortName = shortName[len("speckit."):]
		}

		skillSubdir := filepath.Join(skillsDir, skillName)
		skillFile := filepath.Join(skillSubdir, "SKILL.md")
		if !isDir(skillSubdir) {
			continue
		}
		if !isFile(skillFile) {
			continue
		}

		coreFile := ""
		if pathExists(coreTemplatesDir) {
			candidate := filepath.Join(coreTemplatesDir, shortName+".md")
			if pathExists(candidate) {
				coreFile = candidate
			}
		}

		if coreFile != "" {
			content, err := os.ReadFile(coreFile)
			if err != nil {
				continue
			}
			frontmatter, body := parseFrontmatterOM(string(content))
			if selectedAIIsStr {
				body = registrar.ResolveSkillPlaceholders(selectedAI, frontmatter, body, m.projectRoot)
				body = resolveSkillCommandRefs(body, selectedAI)
			}
			originalDesc := asString(frontmatter.GetOr("description", ""))
			enhancedDesc := originalDesc
			if enhancedDesc == "" {
				enhancedDesc = skillDescriptionOr(shortName, "Spec-kit workflow command: "+shortName)
			}
			frontmatterData := registrar.BuildSkillFrontmatter(asString(selectedAIVal), skillName, enhancedDesc, "templates/commands/"+shortName+".md")
			registrar.ApplyArgumentHint(frontmatter, frontmatterData, supportsArgumentHint)
			frontmatterText := util.DumpFrontmatter(frontmatterData)
			skillTitle := skillTitleFromCommand(shortName)
			skillContent := "---\n" + frontmatterText + "\n---\n\n# Speckit " + skillTitle + " Skill\n\n" + body + "\n"
			if integration != nil {
				skillContent = integration.PostProcessSkillContent(skillContent)
			}
			_ = os.WriteFile(skillFile, []byte(skillContent), 0o644)
			continue
		}

		if restore, ok := restoreIndex[skillName]; ok {
			content, err := os.ReadFile(restore.sourceFile)
			if err != nil {
				continue
			}
			frontmatter, body := parseFrontmatterOM(string(content))
			if selectedAIIsStr {
				body = registrar.ResolveSkillPlaceholders(selectedAI, frontmatter, body, m.projectRoot)
				body = resolveSkillCommandRefs(body, selectedAI)
			}
			commandName := restore.commandName
			titleName := skillTitleFromCommand(commandName)
			desc := frontmatter.GetOr("description", "Extension command: "+commandName)
			frontmatterData := registrar.BuildSkillFrontmatter(asString(selectedAIVal), skillName, desc, restore.source)
			registrar.ApplyArgumentHint(frontmatter, frontmatterData, supportsArgumentHint)
			frontmatterText := util.DumpFrontmatter(frontmatterData)
			skillContent := "---\n" + frontmatterText + "\n---\n\n# " + titleName + " Skill\n\n" + body + "\n"
			if integration != nil {
				skillContent = integration.PostProcessSkillContent(skillContent)
			}
			_ = os.WriteFile(skillFile, []byte(skillContent), 0o644)
		} else {
			_ = os.RemoveAll(skillSubdir)
		}
	}
}

// extRestoreInfo indexes an extension-backed skill's restore data.
type extRestoreInfo struct {
	commandName string
	sourceFile  string
	source      string
}

// buildExtensionSkillRestoreIndex ports
// PresetManager._build_extension_skill_restore_index.
func (m *PresetManager) buildExtensionSkillRestoreIndex() map[string]extRestoreInfo {
	resolver := NewPresetResolver(m.projectRoot)
	extensionsDir := filepath.Join(m.projectRoot, ".specify", "extensions")
	restoreIndex := map[string]extRestoreInfo{}

	for _, e := range resolver.getAllExtensionsByPriority() {
		extDir := filepath.Join(extensionsDir, e.extID)
		manifestPath := filepath.Join(extDir, "extension.yml")
		if !isFile(manifestPath) {
			continue
		}
		manifest, err := loadExtManifest(manifestPath)
		if err != nil {
			continue
		}
		extRoot, err := filepath.Abs(extDir)
		if err != nil {
			continue
		}
		for _, cmdInfo := range manifest.commands() {
			cmdName, nameOK := cmdInfo["name"].(string)
			cmdFileRel, fileOK := cmdInfo["file"].(string)
			if !nameOK || !fileOK {
				continue
			}
			if filepath.IsAbs(cmdFileRel) {
				continue
			}
			sourceFile := filepath.Join(extRoot, cmdFileRel)
			if !pathIsRelativeTo(sourceFile, extRoot) {
				continue
			}
			if !isFile(sourceFile) {
				continue
			}
			info := extRestoreInfo{commandName: cmdName, sourceFile: sourceFile, source: "extension:" + manifest.ID()}
			modernSkillName, legacySkillName := skillNamesForCommand(cmdName)
			if _, ok := restoreIndex[modernSkillName]; !ok {
				restoreIndex[modernSkillName] = info
			}
			if legacySkillName != modernSkillName {
				if _, ok := restoreIndex[legacySkillName]; !ok {
					restoreIndex[legacySkillName] = info
				}
			}
		}
	}
	return restoreIndex
}

// registerForNonSkillAgents ports PresetManager._register_for_non_skill_agents.
func (m *PresetManager) registerForNonSkillAgents(reg *registrar.CommandRegistrar, commands []registrar.CommandInfo, sourceID, sourceDir string) {
	_, _ = reg.RegisterCommandsForNonSkillAgents(commands, sourceID, sourceDir, m.projectRoot, nil, false)
}

// registerCommandFromPath ports PresetManager._register_command_from_path.
func (m *PresetManager) registerCommandFromPath(reg *registrar.CommandRegistrar, cmdName string, cmdPath *ref, sourceID string) {
	if !cmdPath.exists() {
		return
	}
	// DEVIATION: a bundled (embedded) winning layer cannot be registered through
	// the registrar, which reads command files from the OS filesystem. In the
	// Python wheel the core_pack is on disk; here it is embedded, so this rare
	// bundled-core reconciliation path is skipped.
	if cmdPath.bundled {
		return
	}
	cmdTmpl := registrar.CommandInfo{Name: cmdName, File: cmdPath.base()}

	if sourceID != "" && !strings.HasPrefix(sourceID, "preset:") {
		extensionsDir := filepath.Join(m.projectRoot, ".specify", "extensions")
		if entries, err := os.ReadDir(extensionsDir); err == nil {
			for _, d := range entries {
				if !d.IsDir() {
					continue
				}
				extDir := filepath.Join(extensionsDir, d.Name())
				if pathIsRelativeTo(cmdPath.path, extDir) {
					manifestPath := filepath.Join(extDir, "extension.yml")
					if pathExists(manifestPath) {
						if extManifest, err := loadExtManifest(manifestPath); err == nil {
							for _, cmd := range extManifest.commands() {
								if asString(cmd["name"]) == cmdName {
									if aliases := stringListField(cmd, "aliases"); len(aliases) > 0 {
										cmdTmpl.Aliases = aliases
									}
									break
								}
							}
						}
					}
					break
				}
			}
		}
	}
	m.registerForNonSkillAgents(reg, []registrar.CommandInfo{cmdTmpl}, sourceID, filepath.Dir(cmdPath.path))
}

// reconcileComposedCommands ports PresetManager._reconcile_composed_commands.
func (m *PresetManager) reconcileComposedCommands(commandNames []string) error {
	if len(commandNames) == 0 {
		return nil
	}
	resolver := NewPresetResolver(m.projectRoot)
	reg := registrar.NewCommandRegistrar()
	presetsByPriority := m.registry.listByPriority(false)

	for _, cmdName := range commandNames {
		layers := resolver.collectAllLayers(cmdName, "command")
		if len(layers) == 0 {
			continue
		}
		topIsReplace := layers[0].strategy == "replace"
		hasComposition := false
		if !topIsReplace {
			for _, l := range layers {
				if l.strategy != "replace" {
					hasComposition = true
					break
				}
			}
		}

		if !hasComposition {
			topPath := layers[0].ref
			registered := false
			for _, pe := range presetsByPriority {
				packDir := filepath.Join(m.presetsDir, pe.ID)
				if topPath.isRelativeTo(packDir) {
					if manifest := resolver.getManifest(packDir); manifest != nil {
						for _, tmpl := range manifest.Templates() {
							if asString(tmpl["name"]) == cmdName && asString(tmpl["type"]) == "command" {
								m.registerForNonSkillAgents(reg, []registrar.CommandInfo{cmdInfo(tmpl, "")}, manifest.ID(), packDir)
								registered = true
								break
							}
						}
					}
					break
				}
			}
			if !registered {
				source := layers[0].source
				if strings.HasPrefix(source, "extension:") {
					extID := sourceExtID(source)
					extDir := filepath.Join(m.projectRoot, ".specify", "extensions", extID)
					extManifestPath := filepath.Join(extDir, "extension.yml")
					if pathExists(extManifestPath) {
						if extManifest, err := loadExtManifest(extManifestPath); err == nil {
							var matching []registrar.CommandInfo
							for _, c := range extManifest.commands() {
								if asString(c["name"]) == cmdName {
									matching = append(matching, cmdInfo(c, ""))
								}
							}
							if len(matching) > 0 {
								note := "\n<!-- Extension: " + extID + " -->\n<!-- Config: .specify/extensions/" + extID + "/ -->\n"
								_, _ = reg.RegisterCommandsForNonSkillAgents(matching, extID, extDir, m.projectRoot, &note, false)
								registered = true
							}
						}
					}
				}
				if !registered {
					sourceID := source
					if strings.HasPrefix(source, "extension:") {
						sourceID = sourceExtID(source)
					}
					m.registerCommandFromPath(reg, cmdName, topPath, sourceID)
				}
			}
		} else {
			composed, found, err := resolver.resolveContent(cmdName, "command")
			if err != nil {
				return err
			}
			if !found {
				cmdNamesToUnregister := []string{cmdName}
				for _, pe := range presetsByPriority {
					pd := filepath.Join(m.presetsDir, pe.ID)
					if mm := resolver.getManifest(pd); mm != nil {
						for _, t := range mm.Templates() {
							if asString(t["name"]) == cmdName && asString(t["type"]) == "command" {
								cmdNamesToUnregister = append(cmdNamesToUnregister, stringListField(t, "aliases")...)
								break
							}
						}
					}
				}
				unreg := map[string][]string{}
				for _, agent := range agentOrder() {
					if agentExtension(agent) != "/SKILL.md" {
						unreg[agent] = cmdNamesToUnregister
					}
				}
				_ = reg.UnregisterCommands(unreg, m.projectRoot)
				continue
			}

			registered := false
			for _, pe := range presetsByPriority {
				packDir := filepath.Join(m.presetsDir, pe.ID)
				manifest := resolver.getManifest(packDir)
				if manifest == nil {
					continue
				}
				matched := false
				for _, tmpl := range manifest.Templates() {
					if asString(tmpl["name"]) == cmdName && asString(tmpl["type"]) == "command" {
						composedDir := filepath.Join(packDir, ".composed")
						if err := os.MkdirAll(composedDir, 0o755); err != nil {
							return err
						}
						composedFile := filepath.Join(composedDir, cmdName+".md")
						if err := os.WriteFile(composedFile, []byte(composed), 0o644); err != nil {
							return err
						}
						m.registerForNonSkillAgents(reg, []registrar.CommandInfo{cmdInfo(tmpl, ".composed/"+cmdName+".md")}, manifest.ID(), packDir)
						registered = true
						matched = true
						break
					}
				}
				if matched {
					break
				}
			}
			if !registered {
				sharedComposed := filepath.Join(m.presetsDir, ".composed")
				if err := os.MkdirAll(sharedComposed, 0o755); err != nil {
					return err
				}
				composedFile := filepath.Join(sharedComposed, cmdName+".md")
				if err := os.WriteFile(composedFile, []byte(composed), 0o644); err != nil {
					return err
				}
				source := layers[0].source
				sourceID := source
				if strings.HasPrefix(source, "extension:") {
					sourceID = sourceExtID(source)
				}
				m.registerCommandFromPath(reg, cmdName, &ref{path: composedFile}, sourceID)
			}
		}
	}
	return nil
}

// reconcileSkills ports PresetManager._reconcile_skills.
func (m *PresetManager) reconcileSkills(commandNames []string) error {
	if len(commandNames) == 0 {
		return nil
	}
	resolver := NewPresetResolver(m.projectRoot)
	skillsDir := m.getSkillsDir()
	presetsByPriority := m.registry.listByPriority(false)

	presetCmds := map[string][]string{}
	type nonPresetSkill struct {
		skillName string
		cmdName   string
		layer     layerInfo
	}
	var nonPresetSkills []nonPresetSkill

	for _, cmdName := range commandNames {
		layers := resolver.collectAllLayers(cmdName, "command")
		if len(layers) == 0 {
			continue
		}

		if skillsDir != "" {
			skillName, _ := skillNamesForCommand(cmdName)
			skillSubdir := filepath.Join(skillsDir, skillName)
			if !pathExists(skillSubdir) {
				wasManaged := false
				for _, pe := range presetsByPriority {
					if containsString(metaRegisteredSkills(pe.Meta), skillName) {
						wasManaged = true
						break
					}
				}
				if wasManaged {
					_ = os.MkdirAll(skillSubdir, 0o755)
				}
			}
		}

		topPath := layers[0].ref
		foundPreset := false
		for _, pe := range presetsByPriority {
			packDir := filepath.Join(m.presetsDir, pe.ID)
			if topPath.isRelativeTo(packDir) {
				presetCmds[pe.ID] = append(presetCmds[pe.ID], cmdName)
				foundPreset = true
				break
			}
		}
		if !foundPreset {
			skillName, _ := skillNamesForCommand(cmdName)
			nonPresetSkills = append(nonPresetSkills, nonPresetSkill{skillName: skillName, cmdName: cmdName, layer: layers[0]})
		}
	}

	if len(nonPresetSkills) > 0 && skillsDir != "" {
		var coreExtSkills []nonPresetSkill
		var overrideSkills []nonPresetSkill
		for _, item := range nonPresetSkills {
			if item.layer.source == "project override" {
				overrideSkills = append(overrideSkills, item)
			} else {
				coreExtSkills = append(coreExtSkills, item)
			}
		}

		if len(coreExtSkills) > 0 {
			names := make([]string, len(coreExtSkills))
			for i, s := range coreExtSkills {
				names[i] = s.skillName
			}
			m.unregisterSkills(names, m.presetsDir)
		}

		for _, item := range overrideSkills {
			m.restoreOverrideSkill(skillsDir, item.skillName, item.cmdName, item.layer)
		}
	}

	for packID, cmds := range presetCmds {
		packDir := filepath.Join(m.presetsDir, packID)
		manifestPath := filepath.Join(packDir, "preset.yml")
		if !pathExists(manifestPath) {
			continue
		}
		manifest, err := NewPresetManifest(manifestPath)
		if err != nil {
			continue
		}
		cmdsSet := map[string]bool{}
		for _, c := range cmds {
			cmdsSet[c] = true
		}
		if _, err := m.registerSkillsFiltered(manifest, packDir, cmdsSet); err != nil {
			return err
		}
	}
	return nil
}

// restoreOverrideSkill ports the override-backed skill restoration inside
// _reconcile_skills (best-effort).
func (m *PresetManager) restoreOverrideSkill(skillsDir, skillName, cmdName string, topLayer layerInfo) {
	skillSubdir := filepath.Join(skillsDir, skillName)
	if err := os.MkdirAll(skillSubdir, 0o755); err != nil {
		return
	}
	skillFile := filepath.Join(skillSubdir, "SKILL.md")

	content, err := topLayer.ref.readText()
	if err != nil {
		return
	}
	fm, body := parseFrontmatterOM(content)
	shortName := cmdName
	if strings.HasPrefix(shortName, "speckit.") {
		shortName = shortName[len("speckit."):]
	}
	desc := asString(fm.GetOr("description", ""))
	if desc == "" {
		desc = skillDescriptionOr(strings.ReplaceAll(shortName, ".", "-"), "Command: "+shortName)
	}
	initOpts := initoptions.LoadInitOptions(m.projectRoot)
	selectedAIVal := initOpts["ai"]
	if selectedAI, ok := selectedAIVal.(string); ok {
		body = registrar.ResolveSkillPlaceholders(selectedAI, fm, body, m.projectRoot)
		body = resolveSkillCommandRefs(body, selectedAI)
	}
	integration := integrations.For(asString(selectedAIVal))
	fmData := registrar.BuildSkillFrontmatter(asString(selectedAIVal), skillName, desc, "override:"+cmdName)
	supportsArgumentHint := asString(selectedAIVal) == "claude"
	registrar.ApplyArgumentHint(fm, fmData, supportsArgumentHint)
	fmText := util.DumpFrontmatter(fmData)
	skillTitle := skillTitleFromCommand(cmdName)
	skillContent := "---\n" + fmText + "\n---\n\n# Speckit " + skillTitle + " Skill\n\n" + body + "\n"
	if integration != nil {
		skillContent = integration.PostProcessSkillContent(skillContent)
	}
	_ = os.WriteFile(skillFile, []byte(skillContent), 0o644)
}

// sourceExtID extracts the ext_id from a layer source like
// "extension:<id> v1.2" — split on ':' then on ' '.
func sourceExtID(source string) string {
	_, rest, _ := strings.Cut(source, ":")
	id, _, _ := strings.Cut(rest, " ")
	return id
}

func containsString(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}
