// This file ports the Zed editor integration
// (src/specify_cli/integrations/zed/__init__.py). Zed uses the
// .agents/skills/speckit-<name>/SKILL.md layout, so Spec Kit commands are
// exposed as project-local skills invokable from Zed's slash-command menu. It
// embeds the Skills format base and overrides only options() (no declared CLI
// options).
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// ZedIntegration ports ZedIntegration (Zed editor skills).
type ZedIntegration struct {
	SkillsIntegration
}

// Options ports ZedIntegration.options: no declared CLI options.
func (z *ZedIntegration) Options() []agents.IntegrationOption {
	return []agents.IntegrationOption{}
}

func init() {
	RegisterOverride("zed", func(m *agents.IntegrationMeta) Integration {
		return &ZedIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
