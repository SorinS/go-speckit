// This file holds the CommandRegistrar type, its constructor, the sentinel
// error used to mirror Python's ValueError vs OSError distinction, the command
// input model, and the deferred-import hooks. Ports the class scaffolding of
// CommandRegistrar and the two cross-package callables it reaches through
// deferred imports (presets._substitute_core_template and
// specify_cli.resolve_active_skills_dir).

package registrar

// CommandInfo is a single command entry. Mirrors the dicts in the Python
// commands list: {"name", "file", "aliases"}.
type CommandInfo struct {
	Name    string
	File    string
	Aliases []string
}

// CommandRegistrar handles registration of commands with AI agents. Ports the
// Python class of the same name. Instance state is the per-agent config map
// (AGENT_CONFIGS) plus its registry-ordered key list.
type CommandRegistrar struct {
	configs    map[string]*agentConfig
	configKeys []string
}

// NewCommandRegistrar constructs a registrar with AGENT_CONFIGS derived from the
// integration registry. Ports CommandRegistrar.__init__ / _ensure_configs.
func NewCommandRegistrar() *CommandRegistrar {
	configs, order := buildAgentConfigs()
	return &CommandRegistrar{configs: configs, configKeys: order}
}

// ValueError mirrors Python's ValueError so callers (register_commands_for_*)
// can distinguish it from OSError, matching the try/except branches in
// agents.py.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// SubstituteCoreTemplate is the deferred hook for presets._substitute_core_template,
// used when a command frontmatter declares strategy: "wrap". It returns the
// substituted body and the core template frontmatter. It is wired by the
// presets package; when nil (e.g. no preset system loaded) the wrap branch is a
// no-op. This only matters for preset commands with strategy: "wrap" — built-in
// core templates never set it.
var SubstituteCoreTemplate func(body, cmdName, projectRoot string, r *CommandRegistrar) (string, *OrderedMap, error)

// ResolveActiveSkillsDir is the deferred hook for
// specify_cli.resolve_active_skills_dir. It returns the recovered active
// skills directory and whether one was found (ok=false mirrors Python None);
// an error mirrors the (ValueError, OSError) the caller catches to skip
// recovery. When nil it behaves as "returned None" (recovery skipped) — that
// path only runs under create_missing_active_skills_dir.
var ResolveActiveSkillsDir func(projectRoot string) (string, bool, error)
