// This file ports base.SkillsIntegration — the concrete base for integrations
// that install commands as agent skills (speckit-<name>/SKILL.md layout).
package integrations

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

// SkillsIntegration ports base.SkillsIntegration. Its invoke_separator is "-"
// (carried in the registry metadata).
type SkillsIntegration struct {
	Base
}

// BuildExecArgs ports SkillsIntegration.build_exec_args (uses “--model“).
func (si *SkillsIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	if !si.Info.Config.RequiresCLI {
		return nil
	}
	args := []string{si.resolveExecutable(), "-p", prompt}
	args = si.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--output-format", "json")
	}
	return args
}

// BuildCommandInvocation ports SkillsIntegration.build_command_invocation:
// “/speckit-<stem>“ (hyphenated).
func (si *SkillsIntegration) BuildCommandInvocation(name, args string) string {
	stem := strings.TrimPrefix(name, "speckit.")
	invocation := "/speckit-" + strings.ReplaceAll(stem, ".", "-")
	if args != "" {
		invocation = invocation + " " + args
	}
	return invocation
}

// PostProcessSkillContent ports SkillsIntegration.post_process_skill_content:
// inject the dot-to-hyphen hook-command note.
func (si *SkillsIntegration) PostProcessSkillContent(content string) string {
	return injectHookCommandNote(content)
}

// skillsDest ports SkillsIntegration.skills_dest.
func (si *SkillsIntegration) skillsDest(root string) (string, error) {
	folder := si.Info.Config.Folder
	if folder == "" {
		return "", fmt.Errorf(
			"%s.config is missing required 'folder' entry.", si.Info.Key)
	}
	subdir := si.Info.Config.CommandsSubdir
	if subdir == "" {
		subdir = "skills"
	}
	return filepath.Join(root, folder, subdir), nil
}

var hookNoteRe = regexp.MustCompile(
	`(?m)^([ \t]*)(- For each executable hook, output the following[^\r\n]*)(\r\n|\n|$)`)

// injectHookCommandNote ports SkillsIntegration._inject_hook_command_note.
func injectHookCommandNote(content string) string {
	note := strings.TrimRight(hookCommandNote, "\n")
	matches := hookNoteRe.FindAllStringSubmatchIndex(content, -1)
	if matches == nil {
		return content
	}
	var b strings.Builder
	last := 0
	for _, mi := range matches {
		start, end := mi[0], mi[1]
		indent := content[mi[2]:mi[3]]
		instruction := content[mi[4]:mi[5]]
		eol := ""
		if mi[6] >= 0 {
			eol = content[mi[6]:mi[7]]
		}
		b.WriteString(content[last:start])
		prev := splitLines(content[:start])
		if len(prev) > 0 && prev[len(prev)-1] == indent+note {
			b.WriteString(content[start:end]) // note already present; unchanged
		} else {
			if eol == "" {
				eol = "\n"
			}
			b.WriteString(indent + note + eol + indent + instruction + eol)
		}
		last = end
	}
	b.WriteString(content[last:])
	return b.String()
}

// quoteSkillValue ports the local “_quote“ in SkillsIntegration.setup: escape
// backslashes then double-quotes and wrap in double quotes.
func quoteSkillValue(v string) string {
	escaped := strings.ReplaceAll(v, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}

// Setup ports SkillsIntegration.setup.
func (si *SkillsIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	skillsDir, err := si.skillsDest(root)
	if err != nil {
		return nil, err
	}
	skillsDirResolved, err := resolveProjectRootChecks(root, skillsDir, "Skills", m)
	if err != nil {
		return nil, err
	}

	scriptType := opts.ScriptType
	if scriptType == "" {
		scriptType = "sh"
	}
	argPlaceholder := si.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "$ARGUMENTS"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		rawStr := string(raw)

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

		// Process body through the standard pipeline with the "-" separator.
		processedBody := ProcessTemplate(rawStr, si.Info.Key, scriptType, argPlaceholder, "-")
		if strings.HasPrefix(processedBody, "---") {
			parts := strings.SplitN(processedBody, "---", 3)
			if len(parts) >= 3 {
				processedBody = parts[2]
			}
		}

		description := ""
		if d, ok := frontmatter["description"].(string); ok {
			description = d
		}
		if description == "" {
			description = fmt.Sprintf("Spec Kit: %s workflow", commandName)
		}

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

		skillFile := filepath.Join(skillsDirResolved, skillName, "SKILL.md")
		dst, err := WriteFileAndRecord(skillContent, skillFile, root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dst)
	}
	return created, nil
}
