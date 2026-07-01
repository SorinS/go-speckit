// This file ports src/specify_cli/integrations/zcode/__init__.py — the ZCode
// (Z.AI) integration, a skills-based agent using the
// .zcode/skills/speckit-<name>/SKILL.md layout, invoked in chat with
// $speckit-<name>. The Python subclass overrides no behavioural methods: it only
// declares config/registrar_config and an options() list, both of which are
// carried in the registry metadata (Info.Config / Info.Options). It therefore
// inherits the shared SkillsIntegration format base unchanged.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// ZcodeIntegration ports zcode.ZcodeIntegration (ZCode CLI, Z.AI; skills format).
type ZcodeIntegration struct {
	SkillsIntegration
}

func init() {
	RegisterOverride("zcode", func(m *agents.IntegrationMeta) Integration {
		return &ZcodeIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
