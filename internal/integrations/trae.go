// This file ports src/specify_cli/integrations/trae/__init__.py — the Trae IDE
// integration, a skills-based agent using the
// .trae/skills/speckit-<name>/SKILL.md layout. Explicit command support was
// deprecated since v0.5.1; --skills defaults to True.
//
// The Python subclass overrides only options() (the --skills flag), which the
// Go framework sources from the registry metadata (internal/agents). All other
// behaviour is inherited unchanged from SkillsIntegration, so this file adds no
// method overrides — it only registers the concrete type.
package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// TraeIntegration ports trae.TraeIntegration (Trae IDE skills).
type TraeIntegration struct {
	SkillsIntegration
}

func init() {
	RegisterOverride("trae", func(m *agents.IntegrationMeta) Integration {
		return &TraeIntegration{SkillsIntegration{Base{Info: m}}}
	})
}
