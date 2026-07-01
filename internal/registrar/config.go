// This file ports the per-agent registrar configuration. In Python,
// CommandRegistrar.AGENT_CONFIGS is derived from INTEGRATION_REGISTRY by
// _build_agent_configs (agents.py:22-43): for every integration except
// "generic", it copies the integration's registrar_config dict and propagates
// the class-level invoke_separator and dev_no_symlink attributes.
//
// Here the base fields (dir/format/args/extension) come from
// agents.Registry()[i].Registrar, and invoke_separator/dev_no_symlink come from
// the IntegrationMeta (which already holds each integration's class attribute —
// e.g. Claude's SkillsIntegration invoke_separator="-"). The Go
// agents.RegistrarConfig does not expose the handful of extra registrar_config
// keys that only a few integrations set, so those are supplemented here with a
// citation to the owning integration's __init__.py registrar_config.

package registrar

import (
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
)

// agentConfig mirrors an entry of CommandRegistrar.AGENT_CONFIGS.
type agentConfig struct {
	Dir             string
	Format          string
	Args            string
	Extension       string
	InvokeSeparator string
	DevNoSymlink    bool

	// Supplemental registrar_config keys not exposed by agents.RegistrarConfig.
	InjectName           bool                // cline, forge
	FormatName           func(string) string // cline, forge
	StripFrontmatterKeys []string            // forge
	DetectDir            string              // hermes
	LegacyDir            string              // opencode
	InjectArgumentHint   bool                // claude (has inject_argument_hint method)
}

// buildAgentConfigs derives the ordered AGENT_CONFIGS from the integration
// registry. Ports _build_agent_configs. Returns the configs keyed by agent name
// plus the keys in registry order (Python dicts preserve INTEGRATION_REGISTRY
// order; iteration over AGENT_CONFIGS depends on it).
func buildAgentConfigs() (map[string]*agentConfig, []string) {
	configs := map[string]*agentConfig{}
	var order []string
	for _, meta := range agents.Registry() {
		if meta.Key == "generic" {
			continue
		}
		// Every non-generic integration declares a truthy registrar_config.
		cfg := &agentConfig{
			Dir:             meta.Registrar.Dir,
			Format:          meta.Registrar.Format,
			Args:            meta.Registrar.Args,
			Extension:       meta.Registrar.Extension,
			InvokeSeparator: meta.InvokeSeparator,
			DevNoSymlink:    meta.DevNoSymlink,
		}
		switch meta.Key {
		case "cline":
			// cline/__init__.py registrar_config: inject_name, format_name.
			cfg.InjectName = true
			cfg.FormatName = formatClineCommandName
		case "forge":
			// forge/__init__.py registrar_config: strip_frontmatter_keys,
			// inject_name, format_name.
			cfg.StripFrontmatterKeys = []string{"handoffs"}
			cfg.InjectName = true
			cfg.FormatName = formatForgeCommandName
		case "hermes":
			// hermes/__init__.py registrar_config: detect_dir.
			cfg.DetectDir = ".hermes/skills"
		case "opencode":
			// opencode/__init__.py registrar_config: legacy_dir.
			cfg.LegacyDir = ".opencode/command"
		case "claude":
			// claude/__init__.py defines inject_argument_hint(); apply_argument_hint
			// keys off hasattr(integration, "inject_argument_hint").
			cfg.InjectArgumentHint = true
		}
		configs[meta.Key] = cfg
		order = append(order, meta.Key)
	}
	return configs, order
}

// formatClineCommandName converts a command name to Cline's hyphenated format.
// Ports cline.format_cline_command_name (idempotent).
func formatClineCommandName(cmdName string) string {
	cmdName = strings.ReplaceAll(cmdName, ".", "-")
	if !strings.HasPrefix(cmdName, "speckit-") {
		cmdName = "speckit-" + cmdName
	}
	return cmdName
}

// formatForgeCommandName converts a command name to Forge's hyphenated format.
// Ports forge.format_forge_command_name (idempotent).
func formatForgeCommandName(cmdName string) string {
	if strings.HasPrefix(cmdName, "speckit-") {
		return cmdName
	}
	short := cmdName
	if strings.HasPrefix(short, "speckit.") {
		short = short[len("speckit."):]
	}
	short = strings.ReplaceAll(short, ".", "-")
	return "speckit-" + short
}
