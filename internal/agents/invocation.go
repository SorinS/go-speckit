package agents

// invocation.go ports src/specify_cli/_invocation_style.py — agent
// slash-command invocation-style constants and helpers.

// dollarSkillsAgents render $speckit-<name> (chat invocation) in skills mode.
var dollarSkillsAgents = map[string]bool{"codex": true, "zcode": true}

// alwaysSlashAgents always render /speckit-<name>, regardless of ai_skills.
var alwaysSlashAgents = map[string]bool{"devin": true, "trae": true, "zed": true}

// conditionalSlashAgents render /speckit-<name> only when ai_skills is enabled.
var conditionalSlashAgents = map[string]bool{
	"agy":          true,
	"claude":       true,
	"copilot":      true,
	"cursor-agent": true,
	"hermes":       true,
	"lingma":       true,
	"rovodev":      true,
	"vibe":         true,
}

// IsDollarSkillsAgent reports whether selectedAI uses $speckit-<name>
// invocations. Mirrors _invocation_style.is_dollar_skills_agent.
func IsDollarSkillsAgent(selectedAI string, aiSkillsEnabled bool) bool {
	return dollarSkillsAgents[selectedAI] && aiSkillsEnabled
}

// IsSlashSkillsAgent reports whether selectedAI uses /speckit-<name>
// invocations. Mirrors _invocation_style.is_slash_skills_agent.
func IsSlashSkillsAgent(selectedAI string, aiSkillsEnabled bool) bool {
	if selectedAI == "" {
		return false
	}
	return alwaysSlashAgents[selectedAI] ||
		(conditionalSlashAgents[selectedAI] && aiSkillsEnabled)
}
