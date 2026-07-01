// This file ports the Cursor IDE integration
// (src/specify_cli/integrations/cursor_agent/__init__.py). It embeds the
// Skills format base (.cursor/skills/speckit-<name>/SKILL.md layout) and
// overrides build_exec_args to support opt-in workflow dispatch via the
// cursor-agent CLI, even though the integration keeps requires_cli=False so
// the IDE/skills flow works without the CLI installed.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// CursorAgentIntegration ports CursorAgentIntegration (Cursor skills).
type CursorAgentIntegration struct {
	SkillsIntegration
}

// BuildExecArgs ports CursorAgentIntegration.build_exec_args: always returns
// argv (no requires_cli guard) so workflow dispatch is supported even though
// config sets requires_cli=False. Mirrors CopilotIntegration — dispatch support
// is signalled by overriding build_exec_args, not by requires_cli.
//
// Mandatory headless flags: -p (print/headless), --trust (bypass Workspace
// Trust prompt), --approve-mcps (auto-approve MCP server loading), --force
// (auto-approve tool invocations).
func (c *CursorAgentIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{c.Info.Key, "-p", "--trust", "--approve-mcps", "--force", prompt}
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--output-format", "json")
	}
	return args
}

func init() {
	RegisterOverride("cursor-agent", func(m *agents.IntegrationMeta) Integration {
		return &CursorAgentIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
