// Package agents holds the integration registry metadata and the derived
// AGENT_CONFIG used across the CLI. It mirrors the Python package's
// integration registry (src/specify_cli/integrations) and the constants in
// _agent_config.py / _invocation_style.py.
package agents

// AgentConfig mirrors an entry of AGENT_CONFIG (Python integration.config).
type AgentConfig struct {
	Name           string
	Folder         string
	CommandsSubdir string
	InstallURL     string
	RequiresCLI    bool
}

// RegistrarConfig mirrors integration.registrar_config.
type RegistrarConfig struct {
	Dir       string
	Format    string
	Args      string
	Extension string
}

// IntegrationOption mirrors integrations.base.IntegrationOption.
type IntegrationOption struct {
	Name     string
	IsFlag   bool
	Required bool
	Default  any
	Help     string
}

// IntegrationMeta is the full static metadata for a built-in integration.
// Format names the concrete base class (MarkdownIntegration, TomlIntegration,
// YamlIntegration, SkillsIntegration, or IntegrationBase for Copilot).
type IntegrationMeta struct {
	Key              string
	Format           string
	Config           AgentConfig
	Registrar        RegistrarConfig
	InvokeSeparator  string
	MultiInstallSafe bool
	DevNoSymlink     bool
	Options          []IntegrationOption
}

// DefaultInitIntegration mirrors _agent_config.DEFAULT_INIT_INTEGRATION.
const DefaultInitIntegration = "copilot"

// ScriptTypeChoices mirrors _agent_config.SCRIPT_TYPE_CHOICES (order matters
// for display, so this is kept as parallel slices).
var ScriptTypeChoices = []struct{ Key, Label string }{
	{"sh", "POSIX Shell (bash/zsh)"},
	{"ps", "PowerShell"},
}

// registryByKey indexes registryData by integration key.
var registryByKey = func() map[string]*IntegrationMeta {
	m := make(map[string]*IntegrationMeta, len(registryData))
	for i := range registryData {
		m[registryData[i].Key] = &registryData[i]
	}
	return m
}()

// Registry returns all integrations in registration order.
func Registry() []IntegrationMeta { return registryData }

// Get returns the integration metadata for key, or nil if not registered.
// Mirrors integrations.get_integration.
func Get(key string) *IntegrationMeta { return registryByKey[key] }

// AgentConfigMap mirrors AGENT_CONFIG: key → config for every integration that
// declares a config (all do).
func AgentConfigMap() map[string]AgentConfig {
	m := make(map[string]AgentConfig, len(registryData))
	for i := range registryData {
		m[registryData[i].Key] = registryData[i].Config
	}
	return m
}

// SkillsDir resolves the agent-specific skills directory relative to a project
// root. Mirrors __init__._get_skills_dir: <folder>/skills, or .agents/skills
// for unknown agents.
func SkillsDir(selectedAI string) string {
	if meta := Get(selectedAI); meta != nil && meta.Config.Folder != "" {
		folder := meta.Config.Folder
		for len(folder) > 0 && folder[len(folder)-1] == '/' {
			folder = folder[:len(folder)-1]
		}
		return folder + "/skills"
	}
	return ".agents/skills"
}
