// This file ports the Claude Code integration
// (src/specify_cli/integrations/claude/__init__.py). It embeds the Skills
// format base and overrides post_process_skill_content to inject
// Claude-specific frontmatter flags (user-invocable, disable-model-invocation),
// per-command argument hints, and any fork-context frontmatter.
package integrations

import (
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
)

// claudeArgumentHints ports ARGUMENT_HINTS: command template stem →
// argument-hint text shown inline when a user invokes the slash command.
var claudeArgumentHints = map[string]string{
	"specify":       "Describe the feature you want to specify",
	"plan":          "Optional guidance for the planning phase",
	"tasks":         "Optional task generation constraints",
	"implement":     "Optional implementation guidance or task filter",
	"analyze":       "Optional focus areas for analysis",
	"clarify":       "Optional areas to clarify in the spec",
	"constitution":  "Principles or values for the project constitution",
	"checklist":     "Domain or focus area for the checklist",
	"taskstoissues": "Optional filter or label for GitHub issues",
}

// claudeForkContextCommands ports FORK_CONTEXT_COMMANDS: per-command
// frontmatter overrides for skills that should run in a forked subagent
// context. This is intentionally empty (see the Python source comment); the
// injection mechanism stays in place so a future command can opt in. Each entry
// is an ordered list of key/value pairs to preserve dict iteration order.
var claudeForkContextCommands = map[string][][2]string{}

// ClaudeIntegration ports ClaudeIntegration (Claude Code skills).
type ClaudeIntegration struct {
	SkillsIntegration
}

// PostProcessSkillContent ports ClaudeIntegration.post_process_skill_content:
// inject Claude-specific frontmatter flags, hook notes, and per-command
// frontmatter. Applied by every skill-generation path so command-specific
// frontmatter stays consistent however the SKILL.md was produced.
func (c *ClaudeIntegration) PostProcessSkillContent(content string) string {
	updated := c.SkillsIntegration.PostProcessSkillContent(content)
	updated = claudeInjectFrontmatterFlag(updated, "user-invocable", "true")
	updated = claudeInjectFrontmatterFlag(updated, "disable-model-invocation", "false")

	stem := claudeSkillStemFromContent(updated)
	if stem != "" {
		hint := claudeArgumentHints[stem]
		if hint != "" {
			updated = claudeInjectArgumentHint(updated, hint)
		}
		if forkConfig, ok := claudeForkContextCommands[stem]; ok {
			for _, kv := range forkConfig {
				updated = claudeInjectFrontmatterFlag(updated, kv[0], kv[1])
			}
		}
	}
	return updated
}

// claudeEOL mirrors the line-ending detection in the Python helpers: preserve
// "\r\n" or "\n" as-is, else no trailing newline.
func claudeEOL(line string) string {
	if strings.HasSuffix(line, "\r\n") {
		return "\r\n"
	}
	if strings.HasSuffix(line, "\n") {
		return "\n"
	}
	return ""
}

// claudeInjectArgumentHint ports ClaudeIntegration.inject_argument_hint: insert
// argument-hint after the first description: in YAML frontmatter. Skips
// injection if argument-hint: already exists to avoid duplicate keys.
func claudeInjectArgumentHint(content, hint string) string {
	lines := splitKeepends(content)

	// Pre-scan: bail out if argument-hint already present in frontmatter.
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
		if dashCount == 1 && strings.HasPrefix(stripped, "argument-hint:") {
			return content // already present
		}
	}

	var out strings.Builder
	inFM := false
	dashCount = 0
	injected := false
	for _, line := range lines {
		stripped := strings.TrimRight(line, "\n\r")
		if stripped == "---" {
			dashCount++
			inFM = dashCount == 1
			out.WriteString(line)
			continue
		}
		if inFM && !injected && strings.HasPrefix(stripped, "description:") {
			out.WriteString(line)
			eol := claudeEOL(line)
			escaped := strings.ReplaceAll(hint, "\\", "\\\\")
			escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
			out.WriteString("argument-hint: \"" + escaped + "\"" + eol)
			injected = true
			continue
		}
		out.WriteString(line)
	}
	return out.String()
}

// claudeInjectFrontmatterFlag ports ClaudeIntegration._inject_frontmatter_flag:
// insert "key: value" before the closing --- if not already present.
func claudeInjectFrontmatterFlag(content, key, value string) string {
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
				eol := claudeEOL(line)
				out.WriteString(key + ": " + value + eol)
				injected = true
			}
		}
		out.WriteString(line)
	}
	return out.String()
}

// claudeSkillStemFromContent ports ClaudeIntegration._skill_stem_from_content:
// derive the command stem (e.g. "analyze") from a skill's frontmatter name:
// field, stripping the "speckit-" prefix. Returns "" when no name is present.
func claudeSkillStemFromContent(content string) string {
	dashCount := 0
	for _, line := range splitLines(content) {
		stripped := strings.TrimRight(line, "\r\n")
		if stripped == "---" {
			dashCount++
			if dashCount == 2 {
				break
			}
			continue
		}
		if dashCount == 1 && strings.HasPrefix(stripped, "name:") {
			name := strings.TrimSpace(stripped[len("name:"):])
			name = strings.Trim(name, "\"")
			name = strings.Trim(name, "'")
			if strings.HasPrefix(name, "speckit-") {
				return name[len("speckit-"):]
			}
			return name
		}
	}
	return ""
}

func init() {
	RegisterOverride("claude", func(m *agents.IntegrationMeta) Integration {
		return &ClaudeIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
