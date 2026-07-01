// This file ports src/specify_cli/integrations/lingma/__init__.py — the Lingma
// IDE integration. Lingma is a skills-based agent that uses the
// .lingma/skills/speckit-<name>/SKILL.md layout, and its --skills option
// defaults to True. The Python subclass overrides only options() (a static
// declaration carried here in the registry metadata), so it needs no method
// overrides beyond the embedded SkillsIntegration base.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// LingmaIntegration ports lingma.LingmaIntegration (Lingma IDE, skills format).
type LingmaIntegration struct {
	SkillsIntegration
}

func init() {
	RegisterOverride("lingma", func(m *agents.IntegrationMeta) Integration {
		return &LingmaIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
