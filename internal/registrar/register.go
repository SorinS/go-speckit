// This file ports the filesystem-facing registrar operations: register_commands,
// register_commands_for_all_agents, register_commands_for_non_skill_agents,
// unregister_commands, _resolve_agent_dir, _write_registered_output,
// write_copilot_prompt, _adjust_script_paths, and the path-safety helpers
// (_ensure_inside, _is_safe_command_name, _same_lexical_path).
//
// register_commands reads command source files from a runtime-provided
// source_dir on disk (as the Python does — these are extracted extension/preset
// directories, not the embedded core_pack), so os-level filesystem access is
// the faithful behavior here. Python exceptions become returned errors: a
// *ValueError mirrors Python ValueError; os errors mirror OSError, which the
// all-agents/non-skill callers treat per agents.py.

package registrar

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/util"
)

// adjustScriptPaths normalizes script paths in frontmatter to generated project
// locations. Ports CommandRegistrar._adjust_script_paths (returns a deep copy).
func (r *CommandRegistrar) adjustScriptPaths(frontmatter *OrderedMap) *OrderedMap {
	fm := deepCopyValue(frontmatter).(*OrderedMap)
	if v, ok := fm.Get("scripts"); ok {
		if scripts, ok := v.(*OrderedMap); ok {
			for _, key := range scripts.Keys() {
				if sp, ok := scripts.vals[key].(string); ok {
					scripts.vals[key] = RewriteProjectRelativePaths(sp)
				}
			}
		}
	}
	return fm
}

// RegisterCommands registers commands for a specific agent. Ports
// CommandRegistrar.register_commands. A nil contextNote and empty resolvedDir
// mirror the Python defaults (None). Returns the registered command names.
func (r *CommandRegistrar) RegisterCommands(
	agentName string,
	commands []CommandInfo,
	sourceID, sourceDir, projectRoot string,
	contextNote *string,
	resolvedDir string,
	linkOutputs bool,
) ([]string, error) {
	cfg, ok := r.configs[agentName]
	if !ok {
		return nil, &ValueError{Msg: "Unsupported agent: " + agentName}
	}

	commandsDir := resolvedDir
	if commandsDir == "" {
		commandsDir = r.resolveAgentDir(agentName, cfg, projectRoot)
	}
	if err := os.MkdirAll(commandsDir, 0o755); err != nil {
		return nil, err
	}

	registered := []string{}
	isClineExt := agentName == "cline" && sourceID != "core"
	sourceRoot := resolvePath(sourceDir)

	for _, cmdInfo := range commands {
		cmdName := cmdInfo.Name
		aliases := cmdInfo.Aliases
		cmdFile := cmdInfo.File

		// Guard against path traversal using the shared policy.
		if util.RelativeExtensionPathViolation(cmdFile) != "" {
			continue
		}
		sourceFile := resolvePath(filepath.Join(sourceRoot, cmdFile))
		if !isRelativeToLexical(sourceFile, sourceRoot) {
			continue
		}

		info, err := os.Stat(sourceFile)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}

		contentBytes, err := os.ReadFile(sourceFile)
		if err != nil {
			warn(fmt.Sprintf(
				"Skipping command '%s': could not read source file '%s' (%v).",
				cmdName, cmdFile, err))
			continue
		}
		content := string(contentBytes)

		frontmatter, body := parseFrontmatterNode(content)

		if frontmatter.GetOr("strategy", nil) == "wrap" && SubstituteCoreTemplate != nil {
			newBody, coreFrontmatter, err := SubstituteCoreTemplate(body, cmdName, projectRoot, r)
			if err != nil {
				return nil, err
			}
			body = newBody
			frontmatter = shallowCopyOM(frontmatter)
			for _, key := range []string{"scripts", "agent_scripts"} {
				if !frontmatter.Has(key) && coreFrontmatter != nil && coreFrontmatter.Has(key) {
					v, _ := coreFrontmatter.Get(key)
					frontmatter.Set(key, v)
				}
			}
			frontmatter.Delete("strategy")
		}

		frontmatter = r.adjustScriptPaths(frontmatter)

		for _, key := range cfg.StripFrontmatterKeys {
			frontmatter.Delete(key)
		}

		if cfg.InjectName && isFalsy(frontmatter.GetOr("name", nil)) {
			if cfg.FormatName != nil {
				frontmatter.Set("name", cfg.FormatName(cmdName))
			} else {
				frontmatter.Set("name", cmdName)
			}
		}

		if isClineExt {
			frontmatter = hyphenateFrontmatterRefs(frontmatter).(*OrderedMap)
			body = hyphenateBodyRefs(body)
		}

		body = convertArgumentPlaceholder(body, "$ARGUMENTS", cfg.Args)

		// Resolve __SPECKIT_COMMAND_*__ tokens using the agent's separator.
		sep := cfg.InvokeSeparator
		if sep == "" {
			sep = "."
		}
		body = resolveCommandRefs(body, sep)

		outputName := computeOutputName(agentName, cmdName, cfg)

		var output string
		switch {
		case cfg.Extension == "/SKILL.md":
			output = r.RenderSkillCommand(agentName, outputName, frontmatter, body, sourceID, cmdFile, projectRoot)
		case cfg.Format == "markdown":
			body = ResolveSkillPlaceholders(agentName, frontmatter, body, projectRoot)
			body = convertArgumentPlaceholder(body, "$ARGUMENTS", cfg.Args)
			output = r.RenderMarkdownCommand(frontmatter, body, sourceID, contextNote)
		case cfg.Format == "toml":
			body = ResolveSkillPlaceholders(agentName, frontmatter, body, projectRoot)
			body = convertArgumentPlaceholder(body, "$ARGUMENTS", cfg.Args)
			output = r.RenderTomlCommand(frontmatter, body, sourceID)
		case cfg.Format == "yaml":
			output = r.RenderYamlCommand(frontmatter, body, sourceID, cmdName)
		default:
			return nil, &ValueError{Msg: "Unsupported format: " + cfg.Format}
		}

		destFile := filepath.Join(commandsDir, outputName+cfg.Extension)
		if err := ensureInside(destFile, commandsDir); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(destFile), 0o755); err != nil {
			return nil, err
		}
		if err := writeRegisteredOutput(destFile, output, sourceDir, agentName, outputName, cfg.Extension, linkOutputs, cfg); err != nil {
			return nil, err
		}

		if agentName == "copilot" {
			if err := writeCopilotPrompt(projectRoot, cmdName); err != nil {
				return nil, err
			}
		}

		registered = append(registered, cmdName)

		for _, alias := range aliases {
			aliasOutputName := computeOutputName(agentName, alias, cfg)

			var aliasOutput string
			if cfg.InjectName {
				aliasFrontmatter := deepCopyValue(frontmatter).(*OrderedMap)
				if cfg.FormatName != nil {
					aliasFrontmatter.Set("name", cfg.FormatName(alias))
				} else {
					aliasFrontmatter.Set("name", alias)
				}

				switch {
				case cfg.Extension == "/SKILL.md":
					aliasOutput = r.RenderSkillCommand(agentName, aliasOutputName, aliasFrontmatter, body, sourceID, cmdFile, projectRoot)
				case cfg.Format == "markdown":
					aliasOutput = r.RenderMarkdownCommand(aliasFrontmatter, body, sourceID, contextNote)
				case cfg.Format == "toml":
					aliasOutput = r.RenderTomlCommand(aliasFrontmatter, body, sourceID)
				case cfg.Format == "yaml":
					aliasOutput = r.RenderYamlCommand(aliasFrontmatter, body, sourceID, alias)
				default:
					return nil, &ValueError{Msg: "Unsupported format: " + cfg.Format}
				}
			} else {
				aliasOutput = output
				if cfg.Extension == "/SKILL.md" {
					aliasOutput = r.RenderSkillCommand(agentName, aliasOutputName, frontmatter, body, sourceID, cmdFile, projectRoot)
				}
			}

			aliasFile := filepath.Join(commandsDir, aliasOutputName+cfg.Extension)
			if err := ensureInside(aliasFile, commandsDir); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(aliasFile), 0o755); err != nil {
				return nil, err
			}
			if err := writeRegisteredOutput(aliasFile, aliasOutput, sourceDir, agentName, aliasOutputName, cfg.Extension, linkOutputs, cfg); err != nil {
				return nil, err
			}
			if agentName == "copilot" {
				if err := writeCopilotPrompt(projectRoot, alias); err != nil {
					return nil, err
				}
			}
			registered = append(registered, alias)
		}
	}

	return registered, nil
}

// writeRegisteredOutput writes a rendered agent artifact, optionally as a
// dev-mode symlink. Ports CommandRegistrar._write_registered_output.
func writeRegisteredOutput(
	destFile, content, sourceDir, agentName, outputName, extension string,
	linkOutputs bool,
	cfg *agentConfig,
) error {
	if !linkOutputs || (cfg != nil && cfg.DevNoSymlink) {
		if isSymlink(destFile) {
			if err := os.Remove(destFile); err != nil {
				return err
			}
		}
		return os.WriteFile(destFile, []byte(content), 0o644)
	}

	relOutput := outputName + extension
	cacheRoot := filepath.Join(sourceDir, ".specify-dev", "agent-commands", agentName)
	cacheFile := filepath.Join(cacheRoot, relOutput)
	if err := ensureInside(cacheFile, cacheRoot); err != nil {
		return err
	}

	fallback := func() error {
		if isSymlink(destFile) {
			if err := os.Remove(destFile); err != nil {
				return err
			}
		}
		return os.WriteFile(destFile, []byte(content), 0o644)
	}

	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o755); err != nil {
		return fallback()
	}
	if err := os.WriteFile(cacheFile, []byte(content), 0o644); err != nil {
		return fallback()
	}
	if pathExists(destFile) || isSymlink(destFile) {
		if err := os.Remove(destFile); err != nil {
			return fallback()
		}
	}
	target, err := filepath.Rel(filepath.Dir(destFile), cacheFile)
	if err != nil {
		return fallback()
	}
	if err := os.Symlink(target, destFile); err != nil {
		return fallback()
	}
	return nil
}

// writeCopilotPrompt generates a companion .prompt.md file for a Copilot agent
// command. Ports CommandRegistrar.write_copilot_prompt.
func writeCopilotPrompt(projectRoot, cmdName string) error {
	promptsDir := filepath.Join(projectRoot, ".github", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		return err
	}
	promptFile := filepath.Join(promptsDir, cmdName+".prompt.md")
	if err := ensureInside(promptFile, promptsDir); err != nil {
		return err
	}
	return os.WriteFile(promptFile, []byte("---\nagent: "+cmdName+"\n---\n"), 0o644)
}

// WriteCopilotPrompt is the exported form of writeCopilotPrompt.
func WriteCopilotPrompt(projectRoot, cmdName string) error {
	return writeCopilotPrompt(projectRoot, cmdName)
}

// resolveAgentDir returns the agent command directory, falling back to
// legacy_dir. Ports CommandRegistrar._resolve_agent_dir.
func (r *CommandRegistrar) resolveAgentDir(agentName string, cfg *agentConfig, projectRoot string) string {
	dirStr := cfg.Dir
	var agentDir string
	if strings.HasPrefix(dirStr, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			home = ""
		}
		agentDir = filepath.Join(home, strings.TrimLeft(dirStr[1:], "/"))
	} else if filepath.IsAbs(dirStr) {
		agentDir = dirStr
	} else {
		agentDir = filepath.Join(projectRoot, dirStr)
	}

	if !pathExistsLexical(agentDir) {
		if cfg.LegacyDir != "" {
			legacyDir := filepath.Join(projectRoot, cfg.LegacyDir)
			if pathExistsLexical(legacyDir) {
				warn(fmt.Sprintf(
					"Found legacy '%s' directory for %s. Run 'specify integration upgrade %s' to migrate to '%s'.",
					cfg.LegacyDir, agentName, agentName, cfg.Dir))
				return legacyDir
			}
		}
	}
	return agentDir
}

// RegisterCommandsForAllAgents registers commands for all detected agents in the
// project. Ports CommandRegistrar.register_commands_for_all_agents.
func (r *CommandRegistrar) RegisterCommandsForAllAgents(
	commands []CommandInfo,
	sourceID, sourceDir, projectRoot string,
	contextNote *string,
	linkOutputs, createMissingActiveSkillsDir bool,
) (map[string][]string, error) {
	results := map[string][]string{}

	activeSkillsAgent := ""
	if createMissingActiveSkillsDir {
		activeSkillsAgent = r.activeSkillsAgent(projectRoot)
	}
	activeSkillsDir := ""
	if activeSkillsAgent != "" {
		if c := r.configs[activeSkillsAgent]; c != nil && c.Extension == "/SKILL.md" {
			activeSkillsDir = r.resolveAgentDir(activeSkillsAgent, c, projectRoot)
		}
	}

	activeCreatedSkillsDir := ""
	for _, agentName := range r.configKeys {
		cfg := r.configs[agentName]
		activeSkillsOutput := agentName == activeSkillsAgent && cfg.Extension == "/SKILL.md"
		recoveredActiveSkillsDir := ""
		recoveredOK := false

		// detect_dir first (project-local marker), falling back to the
		// resolved dir for output.
		if cfg.DetectDir != "" {
			detectPath := filepath.Join(projectRoot, cfg.DetectDir)
			if !isDir(detectPath) {
				if !activeSkillsOutput {
					continue
				}
				if ResolveActiveSkillsDir == nil {
					continue
				}
				dir, ok, err := ResolveActiveSkillsDir(projectRoot)
				if err != nil {
					continue
				}
				recoveredActiveSkillsDir, recoveredOK = dir, ok
				if !recoveredOK || !isDir(detectPath) {
					continue
				}
				activeCreatedSkillsDir = recoveredActiveSkillsDir
			}
		}

		agentDir := r.resolveAgentDir(agentName, cfg, projectRoot)
		sharesActiveSkillsDir := activeSkillsDir != "" &&
			agentName != activeSkillsAgent &&
			cfg.Extension == "/SKILL.md" &&
			sameLexicalPath(agentDir, activeSkillsDir)
		if sharesActiveSkillsDir {
			continue
		}

		agentDirExisted := isDir(agentDir)
		registerMissingActiveSkillsAgent := !agentDirExisted && activeSkillsOutput
		if registerMissingActiveSkillsAgent {
			if !recoveredOK {
				if ResolveActiveSkillsDir == nil {
					continue
				}
				dir, ok, err := ResolveActiveSkillsDir(projectRoot)
				if err != nil {
					continue
				}
				recoveredActiveSkillsDir, recoveredOK = dir, ok
				if !recoveredOK {
					continue
				}
			}
			activeCreatedSkillsDir = recoveredActiveSkillsDir
		}

		createdByActiveAgent := activeCreatedSkillsDir != "" &&
			sameLexicalPath(agentDir, activeCreatedSkillsDir) &&
			agentName != activeSkillsAgent
		shouldRegister := (agentDirExisted && !createdByActiveAgent) || registerMissingActiveSkillsAgent

		if shouldRegister {
			registered, err := r.RegisterCommands(agentName, commands, sourceID, sourceDir, projectRoot, contextNote, agentDir, linkOutputs)
			if err != nil {
				if _, isValue := err.(*ValueError); isValue {
					continue
				}
				// OSError
				if registerMissingActiveSkillsAgent {
					continue
				}
				return nil, err
			}
			if len(registered) > 0 {
				results[agentName] = registered
			}
			if registerMissingActiveSkillsAgent {
				if recoveredActiveSkillsDir != "" {
					activeCreatedSkillsDir = recoveredActiveSkillsDir
				} else {
					activeCreatedSkillsDir = agentDir
				}
			}
		}
	}

	return results, nil
}

// RegisterCommandsForNonSkillAgents registers commands for all non-skill agents
// in the project. Ports CommandRegistrar.register_commands_for_non_skill_agents.
func (r *CommandRegistrar) RegisterCommandsForNonSkillAgents(
	commands []CommandInfo,
	sourceID, sourceDir, projectRoot string,
	contextNote *string,
	linkOutputs bool,
) (map[string][]string, error) {
	results := map[string][]string{}
	for _, agentName := range r.configKeys {
		cfg := r.configs[agentName]
		if cfg.Extension == "/SKILL.md" {
			continue
		}
		if cfg.DetectDir != "" {
			detectPath := filepath.Join(projectRoot, cfg.DetectDir)
			if !isDir(detectPath) {
				continue
			}
		}
		agentDir := r.resolveAgentDir(agentName, cfg, projectRoot)
		if isDir(agentDir) {
			registered, err := r.RegisterCommands(agentName, commands, sourceID, sourceDir, projectRoot, contextNote, agentDir, linkOutputs)
			if err != nil {
				if _, isValue := err.(*ValueError); isValue {
					continue
				}
				return nil, err
			}
			if len(registered) > 0 {
				results[agentName] = registered
			}
		}
	}
	return results, nil
}

// UnregisterCommands removes previously registered command files from agent
// directories. Ports CommandRegistrar.unregister_commands.
func (r *CommandRegistrar) UnregisterCommands(registeredCommands map[string][]string, projectRoot string) error {
	for agentName, cmdNames := range registeredCommands {
		cfg, ok := r.configs[agentName]
		if !ok {
			continue
		}

		commandsDir := r.resolveAgentDir(agentName, cfg, projectRoot)

		dirsToClean := []string{commandsDir}
		if cfg.LegacyDir != "" {
			legacyDir := filepath.Join(projectRoot, cfg.LegacyDir)
			if pathExists(legacyDir) && legacyDir != commandsDir {
				dirsToClean = append(dirsToClean, legacyDir)
			}
		}

		for _, cmdName := range cmdNames {
			outputName := computeOutputName(agentName, cmdName, cfg)

			namesToClean := []string{outputName}
			if outputName != cmdName && isSafeCommandName(cmdName) {
				namesToClean = append(namesToClean, cmdName)
			}

			for _, targetDir := range dirsToClean {
				for _, name := range namesToClean {
					cmdFile := filepath.Join(targetDir, name+cfg.Extension)
					if err := ensureInside(cmdFile, targetDir); err != nil {
						continue
					}
					if pathExists(cmdFile) || isSymlink(cmdFile) {
						if err := os.Remove(cmdFile); err != nil {
							return err
						}
						// For SKILL.md agents each command lives in its own
						// subdirectory; remove the parent dir when empty.
						parent := filepath.Dir(cmdFile)
						if parent != targetDir && pathExists(parent) {
							_ = os.Remove(parent) // rmdir; ignore non-empty
						}
					}
				}
			}

			if agentName == "copilot" {
				promptFile := filepath.Join(projectRoot, ".github", "prompts", cmdName+".prompt.md")
				if pathExists(promptFile) {
					if err := os.Remove(promptFile); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// activeSkillsAgent returns the initialized skills-backed agent, if skills mode
// is active. Ports CommandRegistrar._active_skills_agent.
func (r *CommandRegistrar) activeSkillsAgent(projectRoot string) string {
	opts := initoptions.LoadInitOptions(projectRoot)

	agentVal, ok := opts["ai"]
	if !ok {
		return ""
	}
	agent, ok := agentVal.(string)
	if !ok || agent == "" {
		return ""
	}
	// Kimi is a native skills integration; when ai_skills is not exactly True,
	// Kimi still uses its existing SKILL.md layout.
	if !initoptions.IsAISkillsEnabled(opts) && agent != "kimi" {
		return ""
	}
	return agent
}

// -- path-safety helpers -----------------------------------------------------

// ensureInside validates that a write target stays within base. Ports
// CommandRegistrar._ensure_inside (lexical, no symlink resolution).
func ensureInside(candidate, base string) error {
	normalized := filepath.Clean(candidate)
	baseNorm := filepath.Clean(base)
	if !isRelativeToLexical(normalized, baseNorm) {
		return &ValueError{Msg: fmt.Sprintf("Output path %q escapes directory %q", candidate, base)}
	}
	return nil
}

// isRelativeToLexical reports whether p is at or under base, lexically (mirrors
// pathlib.PurePath.is_relative_to on normalized paths).
func isRelativeToLexical(p, base string) bool {
	p = filepath.Clean(p)
	base = filepath.Clean(base)
	if p == base {
		return true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	return true
}

// isSafeCommandName rejects names that could escape the commands directory via
// path traversal. Ports CommandRegistrar._is_safe_command_name.
func isSafeCommandName(name string) bool {
	if strings.ContainsRune(name, filepath.Separator) || strings.Contains(name, "/") || strings.Contains(name, `\`) {
		return false
	}
	return filepath.Clean(name) == name
}

// sameLexicalPath compares paths after lexical normalization without resolving
// symlinks. Ports CommandRegistrar._same_lexical_path.
func sameLexicalPath(left, right string) bool {
	return normcase(filepath.Clean(left)) == normcase(filepath.Clean(right))
}

func normcase(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	}
	return p
}

// -- filesystem helpers ------------------------------------------------------

// resolvePath mirrors pathlib.Path.resolve() (non-strict): absolute + symlink
// resolution where possible, else lexical cleaning.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// pathExists follows symlinks (Path.exists()).
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// pathExistsLexical mirrors Path.exists() but is named to signal it is used for
// existence checks in _resolve_agent_dir.
func pathExistsLexical(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// warn emits a non-fatal warning to stderr, mirroring Python's warnings.warn
// for read failures and legacy-directory deprecation notices.
func warn(msg string) {
	fmt.Fprintln(os.Stderr, msg)
}
