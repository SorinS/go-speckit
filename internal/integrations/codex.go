// This file ports the OpenAI Codex CLI integration
// (src/specify_cli/integrations/codex/__init__.py). It embeds the Skills format
// base (.agents/skills/speckit-<name>/SKILL.md layout) and overrides
// build_exec_args to use Codex's non-interactive "codex exec" mode.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// CodexIntegration ports CodexIntegration (OpenAI Codex CLI skills).
type CodexIntegration struct {
	SkillsIntegration
}

// BuildExecArgs ports CodexIntegration.build_exec_args: Codex uses
// "codex exec \"prompt\"" for non-interactive mode. argv[0] is resolved via the
// shared executable resolver so operators can override the binary with
// SPECKIT_INTEGRATION_CODEX_EXECUTABLE. Output is requested as JSON via --json.
func (c *CodexIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{c.resolveExecutable(), "exec", prompt}
	args = c.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--json")
	}
	return args
}

func init() {
	RegisterOverride("codex", func(m *agents.IntegrationMeta) Integration {
		return &CodexIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
