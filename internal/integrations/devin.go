// This file ports src/specify_cli/integrations/devin/__init__.py — the Devin
// for Terminal (Cognition AI) integration, a skills-based agent using the
// .devin/skills/speckit-<name>/SKILL.md layout that reads project context from
// AGENTS.md and is invoked via /<name> inside an interactive `devin` session.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// DevinIntegration ports DevinIntegration — Cognition AI's Devin for Terminal.
type DevinIntegration struct {
	SkillsIntegration
}

// BuildExecArgs ports DevinIntegration.build_exec_args.
//
// Devin supports `devin -p <prompt>` for single-turn execution and `--model`
// for model selection, but its CLI has no flag for structured JSON output. When
// output_json is requested, Devin is still dispatched normally and returns
// plain-text stdout instead of structured JSON (the outputJSON argument is
// ignored). Unlike SkillsIntegration.build_exec_args, this override always
// returns args regardless of requires_cli.
func (di *DevinIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{di.resolveExecutable(), "-p", prompt}
	args = di.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

func init() {
	RegisterOverride("devin", func(m *agents.IntegrationMeta) Integration {
		return &DevinIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
