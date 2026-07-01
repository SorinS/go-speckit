// This file provides NewFromMeta, the constructor that maps a registry
// IntegrationMeta to the correct concrete format base. It has no direct
// analogue in base.py — in Python each of the 34 per-agent integrations is a
// subclass that names its base (MarkdownIntegration / TomlIntegration /
// YamlIntegration / SkillsIntegration) at class-definition time. Until those
// per-agent subclasses are ported, this factory selects the format base purely
// from meta.Format so the CLI can build and exercise the shared setup logic.
package integrations

import "github.com/sorins/go-speckit/internal/agents"

// NewFromMeta returns the concrete Integration for meta, chosen by meta.Format.
//
// The Format strings mirror the Python base class names:
//   - "MarkdownIntegration" → *MarkdownIntegration
//   - "TomlIntegration"     → *TomlIntegration
//   - "YamlIntegration"     → *YamlIntegration
//   - "SkillsIntegration"   → *SkillsIntegration
//   - "IntegrationBase"     → *MarkdownIntegration (placeholder for Copilot,
//     whose real subclass overrides come later; the Markdown base is the
//     closest default and lets the build proceed)
//
// Any unrecognised format also falls back to the Markdown base.
func NewFromMeta(meta *agents.IntegrationMeta) Integration {
	base := Base{Info: meta}
	switch meta.Format {
	case "TomlIntegration":
		return &TomlIntegration{Base: base}
	case "YamlIntegration":
		return &YamlIntegration{Base: base}
	case "SkillsIntegration":
		return &SkillsIntegration{Base: base}
	case "MarkdownIntegration", "IntegrationBase":
		return &MarkdownIntegration{Base: base}
	default:
		return &MarkdownIntegration{Base: base}
	}
}
