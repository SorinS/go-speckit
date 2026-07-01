package integrations

import (
	"github.com/sorins/go-speckit/internal/agents"
)

// FirebenderIntegration ports firebender/__init__.py FirebenderIntegration.
//
// Firebender (https://firebender.com/) is an AI coding agent for Android Studio
// and IntelliJ. It reads project-local custom slash commands from
// .firebender/commands/*.mdc, so Spec Kit installs its command templates as
// .mdc command files.
type FirebenderIntegration struct {
	MarkdownIntegration
}

// CommandFilename ports FirebenderIntegration.command_filename: Firebender reads
// custom slash commands from .firebender/commands/*.mdc.
func (fi *FirebenderIntegration) CommandFilename(templateName string) string {
	return "speckit." + templateName + ".mdc"
}

func init() {
	RegisterOverride("firebender", func(m *agents.IntegrationMeta) Integration {
		return &FirebenderIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
