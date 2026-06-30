// Package version ports the version-string lookup and feature-capability
// reporting from src/specify_cli/_assets.py (get_speckit_version) and
// __init__.py (_feature_capabilities). Self check/upgrade lives in self.go.
package version

// SpeckitVersion is the CLI version. It mirrors the Python distribution
// version (pyproject.toml `project.version`) returned by get_speckit_version.
//
// Keep in sync with ~/Dev/Python/spec-kit.git/pyproject.toml.
const SpeckitVersion = "0.12.3.dev0"

// Get returns the current spec-kit version. Mirrors get_speckit_version.
func Get() string { return SpeckitVersion }

// FeatureCapability is a single named capability flag.
type FeatureCapability struct {
	Key     string
	Enabled bool
}

// FeatureCapabilities returns the stable local CLI capability flags, in the
// same insertion order as the Python dict (_feature_capabilities).
func FeatureCapabilities() []FeatureCapability {
	return []FeatureCapability{
		{"controlled_multi_install_integrations", true},
		{"integration_use_command", true},
		{"multi_install_safe_registry_metadata", true},
		{"integration_upgrade_command", true},
		{"self_check_command", true},
		{"workflow_catalog", true},
		{"bundled_templates", true},
	}
}
