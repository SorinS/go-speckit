// This file ports src/specify_cli/integrations/hermes/__init__.py — the Hermes
// Agent integration. Hermes loads skills from ~/.hermes/skills/ (user-global)
// rather than a project-local directory.
package integrations

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

// HermesIntegration ports hermes.HermesIntegration: a skills-based integration
// that installs skills into the user-global ~/.hermes/skills/ directory.
type HermesIntegration struct {
	SkillsIntegration
}

// hermesHomeSkillsDir ports HermesIntegration._hermes_home_skills_dir:
// return ~/.hermes/skills/ — the global skills directory.
func hermesHomeSkillsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hermes", "skills"), nil
}

// Setup ports HermesIntegration.setup: install command templates as global
// Hermes skills under ~/.hermes/skills/speckit-<name>/SKILL.md. No project-local
// SKILL.md copies are created (the global directory is the single source of
// truth); a project-local marker directory (.hermes/skills/ empty) is created so
// extension commands (e.g. git) can detect Hermes as an active integration.
func (hi *HermesIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	// Safety check: verify manifest project_root matches (standard pattern).
	rootResolved := resolveAbs(root)
	if m.ProjectRoot() != rootResolved {
		return nil, fmt.Errorf(
			"manifest.project_root (%s) does not match project_root (%s)",
			m.ProjectRoot(), rootResolved)
	}

	scriptType := opts.ScriptType
	if scriptType == "" {
		scriptType = "sh"
	}
	argPlaceholder := hi.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "$ARGUMENTS"
	}

	globalSkillsDir, err := hermesHomeSkillsDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(globalSkillsDir, 0o777); err != nil {
		return nil, err
	}

	var created []string

	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		rawStr := string(raw)

		// Derive the skill name from the template stem.
		commandName := stemOf(name)
		skillName := "speckit-" + strings.ReplaceAll(commandName, ".", "-")

		// Parse frontmatter for description.
		frontmatter := map[string]any{}
		if strings.HasPrefix(rawStr, "---") {
			parts := strings.SplitN(rawStr, "---", 3)
			if len(parts) >= 3 {
				var fm map[string]any
				if err := yaml.Unmarshal([]byte(parts[1]), &fm); err == nil && fm != nil {
					frontmatter = fm
				}
			}
		}

		// Process body through the standard template pipeline.
		processedBody := ProcessTemplate(rawStr, hi.Info.Key, scriptType, argPlaceholder, hi.Info.InvokeSeparator)
		// Strip the processed frontmatter — we rebuild it for skills.
		if strings.HasPrefix(processedBody, "---") {
			parts := strings.SplitN(processedBody, "---", 3)
			if len(parts) >= 3 {
				processedBody = parts[2]
			}
		}

		// Select description.
		description := ""
		if d, ok := frontmatter["description"].(string); ok {
			description = d
		}
		if description == "" {
			description = fmt.Sprintf("Spec Kit: %s workflow", commandName)
		}

		// Build SKILL.md with manually formatted frontmatter.
		skillContent := "---\n" +
			"name: " + quoteSkillValue(skillName) + "\n" +
			"description: " + quoteSkillValue(description) + "\n" +
			"compatibility: " + quoteSkillValue("Requires spec-kit project structure with .specify/ directory") + "\n" +
			"metadata:\n" +
			"  author: " + quoteSkillValue("github-spec-kit") + "\n" +
			"  source: " + quoteSkillValue("templates/commands/"+name) + "\n" +
			"---\n" +
			processedBody

		skillContent = self.PostProcessSkillContent(skillContent)

		// Write directly to global ~/.hermes/skills/speckit-<name>/SKILL.md.
		skillDir := filepath.Join(globalSkillsDir, skillName)
		if err := os.MkdirAll(skillDir, 0o777); err != nil {
			return nil, err
		}
		skillFile := filepath.Join(skillDir, "SKILL.md")
		normalized := strings.ReplaceAll(skillContent, "\r\n", "\n")
		if err := os.WriteFile(skillFile, []byte(normalized), 0o666); err != nil {
			return nil, err
		}
		created = append(created, skillFile)
	}

	// Create project-local marker directory so extension commands (e.g. git)
	// can detect Hermes as an active integration. Hermes itself ignores this
	// directory — skills live globally.
	if err := os.MkdirAll(filepath.Join(root, ".hermes", "skills"), 0o777); err != nil {
		return nil, err
	}

	return created, nil
}

// Teardown ports HermesIntegration.teardown: remove the project-local marker
// directory (if empty), delegate to manifest.Uninstall for project-local tracked
// files, and remove all speckit-* skills under ~/.hermes/skills/.
func (hi *HermesIntegration) Teardown(root string, m *manifest.IntegrationManifest, force bool) (removed, skipped []string, err error) {
	// Delegate to manifest for project-local tracked files.
	removed, skipped, err = m.Uninstall(root, force)
	if err != nil {
		return removed, skipped, err
	}

	// Remove project-local marker directory if empty.
	localSkillsDir := filepath.Join(root, ".hermes", "skills")
	if hermesDirEmpty(localSkillsDir) {
		if rmErr := os.Remove(localSkillsDir); rmErr == nil {
			hermesDir := filepath.Join(root, ".hermes")
			if hermesDirEmpty(hermesDir) {
				_ = os.Remove(hermesDir)
			}
		}
	}

	// Remove all global Hermes skills for speckit — these are always removed on
	// uninstall regardless of the force flag.
	globalSkillsDir, homeErr := hermesHomeSkillsDir()
	if homeErr != nil {
		return removed, skipped, nil
	}
	if info, statErr := os.Stat(globalSkillsDir); statErr == nil && info.IsDir() {
		entries, _ := os.ReadDir(globalSkillsDir)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, entryName := range names {
			skillDir := filepath.Join(globalSkillsDir, entryName)
			di, dErr := os.Stat(skillDir)
			if dErr != nil || !di.IsDir() {
				continue
			}
			if !strings.HasPrefix(entryName, "speckit-") {
				continue
			}
			if rmErr := os.RemoveAll(skillDir); rmErr != nil {
				skipped = append(skipped, skillDir)
			} else {
				removed = append(removed, skillDir)
			}
		}
	}

	return removed, skipped, nil
}

// hermesDirEmpty reports whether dir exists, is a directory, and has no entries.
func hermesDirEmpty(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return len(entries) == 0
}

// BuildExecArgs ports HermesIntegration.build_exec_args: build a Hermes CLI
// invocation for programmatic dispatch using `hermes chat -Q` for one-shot
// queries, mapping slash-command invocations to skill-based dispatch.
func (hi *HermesIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{hi.resolveExecutable(), "chat", "-Q"}

	if model != "" {
		args = append(args, "-m", model)
	}
	if outputJSON {
		args = append(args, "--json")
	}

	// If prompt starts with a slash command, pass it directly so Hermes can
	// dispatch to the appropriate skill.
	if strings.HasPrefix(prompt, "/") {
		command, remainder, _ := strings.Cut(prompt[1:], " ")
		if command != "" {
			args = append(args, "-s", command)
			if remainder != "" {
				args = append(args, "-q", remainder)
			}
		} else {
			args = append(args, "-q", prompt)
		}
	} else {
		args = append(args, "-q", prompt)
	}

	return args
}

func init() {
	RegisterOverride("hermes", func(m *agents.IntegrationMeta) Integration {
		return &HermesIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
