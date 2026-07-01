// This file ports src/specify_cli/integrations/vibe/__init__.py — the Mistral
// Vibe CLI integration. Vibe is a skills-based agent that uses the
// .vibe/skills/speckit-<name>/SKILL.md layout (enforced since v2.0.0). It
// embeds the Skills format base and overrides post_process_skill_content to
// inject a Vibe-specific "user-invocable" frontmatter flag, plus setup to emit
// a version-compatibility warning.
package integrations

import (
	"fmt"
	"os"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// VibeIntegration ports vibe.VibeIntegration (Mistral Vibe skills).
type VibeIntegration struct {
	SkillsIntegration
}

// vibeEOL mirrors the line-ending detection in the Python helper: preserve
// "\r\n" or "\n" as-is, else no trailing newline.
func vibeEOL(line string) string {
	if strings.HasSuffix(line, "\r\n") {
		return "\r\n"
	}
	if strings.HasSuffix(line, "\n") {
		return "\n"
	}
	return ""
}

// vibeInjectFrontmatterFlag ports VibeIntegration._inject_frontmatter_flag:
// insert "key: value" before the closing --- if not already present. Value
// defaults to "true" in the Python signature; callers pass it explicitly here.
func vibeInjectFrontmatterFlag(content, key, value string) string {
	lines := splitKeepends(content)

	// Pre-scan: bail out if already present in frontmatter.
	dashCount := 0
	for _, line := range lines {
		stripped := strings.TrimRight(line, "\n\r")
		if stripped == "---" {
			dashCount++
			if dashCount == 2 {
				break
			}
			continue
		}
		if dashCount == 1 && strings.HasPrefix(stripped, key+":") {
			return content
		}
	}

	// Inject before the closing --- of frontmatter.
	var out strings.Builder
	dashCount = 0
	injected := false
	for _, line := range lines {
		stripped := strings.TrimRight(line, "\n\r")
		if stripped == "---" {
			dashCount++
			if dashCount == 2 && !injected {
				eol := vibeEOL(line)
				out.WriteString(key + ": " + value + eol)
				injected = true
			}
		}
		out.WriteString(line)
	}
	return out.String()
}

// PostProcessSkillContent ports VibeIntegration.post_process_skill_content:
// apply the shared skills hook-command note, then inject the Vibe-specific
// "user-invocable" frontmatter flag (allows the skill to be invoked by the
// user, not just other agents).
func (vi *VibeIntegration) PostProcessSkillContent(content string) string {
	updated := vi.SkillsIntegration.PostProcessSkillContent(content)
	updated = vibeInjectFrontmatterFlag(updated, "user-invocable", "true")
	return updated
}

// vibeStderrIsTTY reports whether stderr is an interactive terminal, mirroring
// click.secho's auto-detection (colors are stripped when the stream is not a
// TTY).
func vibeStderrIsTTY() bool {
	info, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// vibeWarn ports the click.secho(..., fg="yellow", err=True) call: write a
// yellow warning to stderr (colored only when stderr is a terminal).
func vibeWarn(msg string) {
	if vibeStderrIsTTY() {
		msg = "\x1b[33m" + msg + "\x1b[0m"
	}
	fmt.Fprintln(os.Stderr, msg)
}

// Setup ports VibeIntegration.setup: emit the .vibe/skills compatibility
// warning, then install Vibe skills via the shared SkillsIntegration.setup
// (which dispatches back through self.PostProcessSkillContent to inject the
// Vibe-specific frontmatter flags).
func (vi *VibeIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	vibeWarn("Warning: The .vibe/skills layout requires Mistral Vibe v2.0.0 or newer. " +
		"Please ensure your installation is up to date.")
	return vi.SkillsIntegration.Setup(self, root, m, opts)
}

func init() {
	RegisterOverride("vibe", func(m *agents.IntegrationMeta) Integration {
		return &VibeIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
