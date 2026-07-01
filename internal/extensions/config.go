package extensions

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ConfigManager manages layered configuration for extensions. Ports the Python
// ConfigManager.
//
// Configuration layers (lowest to highest precedence):
//  1. Defaults (from extension.yml config.defaults)
//  2. Project config (.specify/extensions/{id}/{id}-config.yml)
//  3. Local config (.specify/extensions/{id}/local-config.yml)
//  4. Environment variables (SPECKIT_{EXT_ID}_{KEY})
type ConfigManager struct {
	projectRoot  string
	extensionID  string
	extensionDir string
}

// NewConfigManager initializes a config manager for an extension. Ports
// ConfigManager.__init__.
func NewConfigManager(projectRoot, extensionID string) *ConfigManager {
	return &ConfigManager{
		projectRoot:  projectRoot,
		extensionID:  extensionID,
		extensionDir: filepath.Join(projectRoot, ".specify", "extensions", extensionID),
	}
}

// loadYAMLConfig loads configuration from a YAML file. Ports
// ConfigManager._load_yaml_config: returns {} on any read/parse failure.
func (c *ConfigManager) loadYAMLConfig(filePath string) map[string]any {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return map[string]any{}
	}
	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return map[string]any{}
	}
	m, ok := asStringMap(normalizeYAML(parsed))
	if !ok {
		return map[string]any{}
	}
	return m
}

// getExtensionDefaults returns config.defaults from the manifest. Ports
// ConfigManager._get_extension_defaults.
func (c *ConfigManager) getExtensionDefaults() map[string]any {
	manifestPath := filepath.Join(c.extensionDir, "extension.yml")
	if _, err := os.Stat(manifestPath); err != nil {
		return map[string]any{}
	}
	manifestData := c.loadYAMLConfig(manifestPath)
	config, _ := asStringMap(manifestData["config"])
	if config == nil {
		return map[string]any{}
	}
	defaults, _ := asStringMap(config["defaults"])
	if defaults == nil {
		return map[string]any{}
	}
	return defaults
}

func (c *ConfigManager) getProjectConfig() map[string]any {
	return c.loadYAMLConfig(filepath.Join(c.extensionDir, c.extensionID+"-config.yml"))
}

func (c *ConfigManager) getLocalConfig() map[string]any {
	return c.loadYAMLConfig(filepath.Join(c.extensionDir, "local-config.yml"))
}

// getEnvConfig builds a config tree from SPECKIT_{EXT_ID}_{...} environment
// variables. Ports ConfigManager._get_env_config.
func (c *ConfigManager) getEnvConfig() map[string]any {
	envConfig := map[string]any{}
	extIDUpper := strings.ToUpper(strings.ReplaceAll(c.extensionID, "-", "_"))
	prefix := "SPECKIT_" + extIDUpper + "_"

	for _, kv := range os.Environ() {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			continue
		}
		key := kv[:eq]
		value := kv[eq+1:]
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		configPath := strings.Split(strings.ToLower(key[len(prefix):]), "_")

		current := envConfig
		for _, part := range configPath[:len(configPath)-1] {
			next, ok := current[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				current[part] = next
			}
			current = next
		}
		current[configPath[len(configPath)-1]] = value
	}

	return envConfig
}

// mergeConfigs recursively merges override onto base. Ports
// ConfigManager._merge_configs.
func (c *ConfigManager) mergeConfigs(base, override map[string]any) map[string]any {
	result := make(map[string]any, len(base))
	for k, v := range base {
		result[k] = v
	}
	for key, value := range override {
		if existing, ok := result[key]; ok {
			existingMap, em := existing.(map[string]any)
			valueMap, vm := value.(map[string]any)
			if em && vm {
				result[key] = c.mergeConfigs(existingMap, valueMap)
				continue
			}
		}
		result[key] = value
	}
	return result
}

// GetConfig returns the final merged configuration. Ports
// ConfigManager.get_config.
func (c *ConfigManager) GetConfig() map[string]any {
	config := c.getExtensionDefaults()
	config = c.mergeConfigs(config, c.getProjectConfig())
	config = c.mergeConfigs(config, c.getLocalConfig())
	config = c.mergeConfigs(config, c.getEnvConfig())
	return config
}

// GetValue returns a config value by dot-notation path, or def. Ports
// ConfigManager.get_value.
func (c *ConfigManager) GetValue(keyPath string, def any) any {
	current := any(c.GetConfig())
	for _, key := range strings.Split(keyPath, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return def
		}
		v, ok := m[key]
		if !ok {
			return def
		}
		current = v
	}
	return current
}

// HasValue reports whether a config value exists. Ports ConfigManager.has_value.
func (c *ConfigManager) HasValue(keyPath string) bool {
	current := any(c.GetConfig())
	for _, key := range strings.Split(keyPath, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return false
		}
		v, ok := m[key]
		if !ok {
			return false
		}
		current = v
	}
	return true
}
