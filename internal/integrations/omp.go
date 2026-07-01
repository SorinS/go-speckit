// This file ports the Oh My Pi (omp) coding agent integration
// (src/specify_cli/integrations/omp/__init__.py).
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// OmpIntegration ports OmpIntegration (extends MarkdownIntegration).
type OmpIntegration struct {
	MarkdownIntegration
}

// BuildExecArgs ports OmpIntegration.build_exec_args.
//
// Diverges from MarkdownIntegration.build_exec_args because OMP's CLI parser
// treats `-p`/`--print` as a boolean (one-shot mode) and consumes the prompt as
// a positional argument. JSON output is selected via `--mode json`.
func (oi *OmpIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	if !oi.Info.Config.RequiresCLI {
		return nil
	}
	args := []string{oi.resolveExecutable(), "--print"}
	args = oi.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--mode", "json")
	}
	args = append(args, prompt)
	return args
}

func init() {
	RegisterOverride("omp", func(m *agents.IntegrationMeta) Integration {
		return &OmpIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
