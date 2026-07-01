// This file ports src/specify_cli/integrations/opencode/__init__.py.
package integrations

import (
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
)

// OpencodeIntegration ports OpencodeIntegration (extends MarkdownIntegration).
type OpencodeIntegration struct {
	MarkdownIntegration
}

// BuildExecArgs ports OpencodeIntegration.build_exec_args.
func (oi *OpencodeIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{oi.resolveExecutable(), "run"}
	// Apply operator-injected extra args before the prompt-derived
	// --command and the canonical --format/-m flags so Spec Kit's
	// later appends remain authoritative under repeated-flag CLI
	// semantics.
	args = oi.applyExtraArgsEnvVar(args)

	message := prompt
	if strings.HasPrefix(prompt, "/") {
		command, remainder, _ := strings.Cut(prompt[1:], " ")
		if command != "" {
			args = append(args, "--command", command)
			message = remainder
		}
	}

	if model != "" {
		args = append(args, "-m", model)
	}
	if outputJSON {
		args = append(args, "--format", "json")
	}
	if message != "" {
		args = append(args, message)
	}
	return args
}

func init() {
	RegisterOverride("opencode", func(m *agents.IntegrationMeta) Integration {
		return &OpencodeIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
