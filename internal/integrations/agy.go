// This file ports src/specify_cli/integrations/agy/__init__.py — the
// Antigravity (agy) integration. Antigravity is a skills-based agent that uses
// the .agents/skills/speckit-<name>/SKILL.md layout (enforced since v1.20.5).
// It embeds the Skills format base and overrides build_exec_args (agy supports
// neither --model nor JSON output), post_process_skill_content (its own
// dot-to-hyphen hook-command note variant), and setup (a version-compatibility
// warning plus a re-post-processing pass over the written SKILL.md files).
package integrations

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// AgyIntegration ports agy.AgyIntegration (Antigravity IDE, skills format).
type AgyIntegration struct {
	SkillsIntegration
}

// agyHookNoteRe ports the regex in agy._inject_hook_command_note. Note it uses
// \s* for the indent group (the base SkillsIntegration variant uses [ \t]*).
var agyHookNoteRe = regexp.MustCompile(
	`(?m)^(\s*)(- For each executable hook, output the following[^\r\n]*)(\r\n|\n|$)`)

// agyInjectHookCommandNote ports AgyIntegration._inject_hook_command_note:
// insert the dot-to-hyphen note before each hook output instruction. Unlike the
// base SkillsIntegration variant, it short-circuits when "replace dots" already
// appears anywhere in the content and does not do a per-instruction skip check.
func agyInjectHookCommandNote(content string) string {
	if strings.Contains(content, "replace dots") {
		return content
	}
	note := strings.TrimRight(hookCommandNote, "\n")
	matches := agyHookNoteRe.FindAllStringSubmatchIndex(content, -1)
	if matches == nil {
		return content
	}
	var b strings.Builder
	last := 0
	for _, mi := range matches {
		start, end := mi[0], mi[1]
		indent := content[mi[2]:mi[3]]
		instruction := content[mi[4]:mi[5]]
		// eol is empty when the regex matched via $ (final line with no
		// trailing newline); default to "\n" so the note never collapses onto
		// the same line as the instruction.
		eol := ""
		if mi[6] >= 0 {
			eol = content[mi[6]:mi[7]]
		}
		if eol == "" {
			eol = "\n"
		}
		b.WriteString(content[last:start])
		b.WriteString(indent + note + eol + indent + instruction + eol)
		last = end
	}
	b.WriteString(content[last:])
	return b.String()
}

// BuildExecArgs ports AgyIntegration.build_exec_args: agy does not support
// --model or JSON output, so both params are ignored and no extra-args env var
// is applied.
func (a *AgyIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	return []string{a.resolveExecutable(), "--print", prompt}
}

// PostProcessSkillContent ports AgyIntegration.post_process_skill_content:
// inject the agy-variant dot-to-hyphen hook-command note.
func (a *AgyIntegration) PostProcessSkillContent(content string) string {
	return agyInjectHookCommandNote(content)
}

// agyStderrIsTTY reports whether stderr is an interactive terminal, mirroring
// click.secho's auto-detection (colors are stripped when the stream is not a
// TTY).
func agyStderrIsTTY() bool {
	info, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// agyWarn ports the click.secho(..., fg="yellow", err=True) call: write a
// yellow warning to stderr (colored only when stderr is a terminal).
func agyWarn(msg string) {
	if agyStderrIsTTY() {
		msg = "\x1b[33m" + msg + "\x1b[0m"
	}
	fmt.Fprintln(os.Stderr, msg)
}

// Setup ports AgyIntegration.setup: emit the .agents/ compatibility warning,
// install skills via the shared SkillsIntegration.setup (which dispatches back
// through self.PostProcessSkillContent), then re-post-process every written
// SKILL.md, rewriting and re-recording any file that changed.
func (a *AgyIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	agyWarn("Warning: The .agents/ layout requires Antigravity v1.20.5 or newer. " +
		"Please ensure your agy installation is up to date.")

	created, err := a.SkillsIntegration.Setup(self, root, m, opts)
	if err != nil {
		return nil, err
	}

	skillsDir, err := a.skillsDest(root)
	if err != nil {
		return created, err
	}
	skillsDirResolved := resolveAbs(skillsDir)
	rootResolved := resolveAbs(root)

	for _, path := range created {
		pathResolved := resolveAbs(path)
		rel, relErr := filepath.Rel(skillsDirResolved, pathResolved)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if filepath.Base(path) != "SKILL.md" {
			continue
		}

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return created, readErr
		}
		content := string(raw)
		updated := self.PostProcessSkillContent(content)
		if updated != content {
			if writeErr := os.WriteFile(path, []byte(updated), 0o666); writeErr != nil {
				return created, writeErr
			}
			relToRoot, relRootErr := filepath.Rel(rootResolved, pathResolved)
			if relRootErr != nil {
				return created, relRootErr
			}
			if recErr := m.RecordExisting(filepath.ToSlash(relToRoot), false); recErr != nil {
				return created, recErr
			}
		}
	}

	return created, nil
}

func init() {
	RegisterOverride("agy", func(m *agents.IntegrationMeta) Integration {
		return &AgyIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
