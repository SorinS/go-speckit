package presets

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// PresetCatalogEntry represents a single entry in the preset catalog stack.
// Ports the @dataclass PresetCatalogEntry.
type PresetCatalogEntry struct {
	URL            string
	Name           string
	Priority       int
	InstallAllowed bool
	Description    string
}

const presetSchemaVersion = "1.0"

var (
	rePackID      = regexp.MustCompile(`^[a-z0-9-]+$`)
	reCommandName = regexp.MustCompile(`^[a-z0-9.-]+$`)
	reOtherName   = regexp.MustCompile(`^[a-z0-9-]+$`)
)

// PresetManifest represents and validates a preset manifest (preset.yml).
type PresetManifest struct {
	path      string
	data      map[string]any
	templates []map[string]any
}

// NewPresetManifest loads and validates a preset manifest. Ports
// PresetManifest.__init__; returns a PresetValidationError on any failure.
func NewPresetManifest(manifestPath string) (*PresetManifest, error) {
	data, err := loadPresetYAML(manifestPath)
	if err != nil {
		return nil, err
	}
	m := &PresetManifest{path: manifestPath, data: data}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

func loadPresetYAML(pth string) (map[string]any, error) {
	raw, err := os.ReadFile(pth)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newPresetValidationError("Manifest not found: " + pth)
		}
		return nil, newPresetValidationError(fmt.Sprintf("Could not read manifest %s: %v", pth, err))
	}
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, newPresetValidationError(fmt.Sprintf("Invalid YAML in %s: %v", pth, err))
	}
	if doc == nil {
		return map[string]any{}, nil
	}
	norm := normalizeYAML(doc)
	m, ok := norm.(map[string]any)
	if !ok {
		return nil, newPresetValidationError(fmt.Sprintf("Manifest must be a YAML mapping, got %s: %s", pyTypeName(norm), pth))
	}
	return m, nil
}

func (m *PresetManifest) validate() error {
	for _, field := range []string{"schema_version", "preset", "requires", "provides"} {
		if _, ok := m.data[field]; !ok {
			return newPresetValidationError("Missing required field: " + field)
		}
	}

	if asString2(m.data["schema_version"]) != presetSchemaVersion {
		return newPresetValidationError(fmt.Sprintf(
			"Unsupported schema version: %s (expected %s)",
			pyStrScalar(m.data["schema_version"]), presetSchemaVersion))
	}

	pack, packIsMap := m.data["preset"].(map[string]any)
	for _, field := range []string{"id", "name", "version", "description"} {
		if !packIsMap {
			return newPresetValidationError("Missing preset." + field)
		}
		if _, ok := pack[field]; !ok {
			return newPresetValidationError("Missing preset." + field)
		}
	}

	packID := asString(pack["id"])
	if !rePackID.MatchString(packID) {
		return newPresetValidationError(fmt.Sprintf(
			"Invalid preset ID '%s': must be lowercase alphanumeric with hyphens only", packID))
	}

	if !isValidVersion(asString(pack["version"])) {
		return newPresetValidationError("Invalid version: " + pyStrScalar(pack["version"]))
	}

	requires, _ := m.data["requires"].(map[string]any)
	if _, ok := requires["speckit_version"]; !ok {
		return newPresetValidationError("Missing requires.speckit_version")
	}

	provides, _ := m.data["provides"].(map[string]any)
	templatesRaw, _ := provides["templates"].([]any)
	if len(templatesRaw) == 0 {
		return newPresetValidationError("Preset must provide at least one template")
	}

	templates := make([]map[string]any, 0, len(templatesRaw))
	for _, tRaw := range templatesRaw {
		tmpl, isMap := tRaw.(map[string]any)
		if !isMap {
			return newPresetValidationError("Template missing 'type', 'name', or 'file'")
		}
		if !hasKey(tmpl, "type") || !hasKey(tmpl, "name") || !hasKey(tmpl, "file") {
			return newPresetValidationError("Template missing 'type', 'name', or 'file'")
		}

		ttype := asString(tmpl["type"])
		if !validPresetTemplateTypes[ttype] {
			return newPresetValidationError(fmt.Sprintf(
				"Invalid template type '%s': must be one of %s", ttype, sortedSetRepr(validPresetTemplateTypes)))
		}

		filePath := asString(tmpl["file"])
		normalized := path.Clean(filePath)
		if strings.HasPrefix(normalized, "/") || strings.HasPrefix(normalized, "..") {
			return newPresetValidationError(fmt.Sprintf(
				"Invalid template file path '%s': must be a relative path within the preset directory", filePath))
		}

		strategyRaw, hasStrategy := tmpl["strategy"]
		if !hasStrategy {
			strategyRaw = "replace"
		}
		strategyStr, isStr := strategyRaw.(string)
		if !isStr {
			return newPresetValidationError(fmt.Sprintf(
				"Invalid strategy value: must be a string, got %s", pyTypeName(strategyRaw)))
		}
		strategy := strings.ToLower(strategyStr)
		if hasStrategy {
			tmpl["strategy"] = strategy
		}
		if !validPresetStrategies[strategy] {
			return newPresetValidationError(fmt.Sprintf(
				"Invalid strategy '%s': must be one of %s", strategy, sortedSetRepr(validPresetStrategies)))
		}
		if ttype == "script" && !validScriptStrategies[strategy] {
			return newPresetValidationError(fmt.Sprintf(
				"Invalid strategy '%s' for script: scripts only support %s", strategy, sortedSetRepr(validScriptStrategies)))
		}

		tname := asString(tmpl["name"])
		if ttype == "command" {
			if !reCommandName.MatchString(tname) {
				return newPresetValidationError(fmt.Sprintf(
					"Invalid command name '%s': must be lowercase alphanumeric with hyphens and dots only", tname))
			}
		} else {
			if !reOtherName.MatchString(tname) {
				return newPresetValidationError(fmt.Sprintf(
					"Invalid template name '%s': must be lowercase alphanumeric with hyphens only", tname))
			}
		}

		templates = append(templates, tmpl)
	}
	m.templates = templates
	return nil
}

// ID returns the preset ID.
func (m *PresetManifest) ID() string { return asString(m.preset()["id"]) }

// Name returns the preset name.
func (m *PresetManifest) Name() string { return asString(m.preset()["name"]) }

// Version returns the preset version.
func (m *PresetManifest) Version() string { return asString(m.preset()["version"]) }

// Description returns the preset description.
func (m *PresetManifest) Description() string { return asString(m.preset()["description"]) }

// Author returns the preset author (default "").
func (m *PresetManifest) Author() string { return asString(m.preset()["author"]) }

// RequiresSpeckitVersion returns the required spec-kit version range.
func (m *PresetManifest) RequiresSpeckitVersion() string {
	if requires, ok := m.data["requires"].(map[string]any); ok {
		return asString(requires["speckit_version"])
	}
	return ""
}

// Templates returns the list of provided templates (mutable maps).
func (m *PresetManifest) Templates() []map[string]any { return m.templates }

// Tags returns the preset tags (default empty).
func (m *PresetManifest) Tags() []any {
	if v, ok := m.data["tags"].([]any); ok {
		return v
	}
	return []any{}
}

func (m *PresetManifest) preset() map[string]any {
	if p, ok := m.data["preset"].(map[string]any); ok {
		return p
	}
	return map[string]any{}
}

// GetHash calculates the SHA256 hash of the manifest file ("sha256:<hex>").
func (m *PresetManifest) GetHash() (string, error) {
	raw, err := os.ReadFile(m.path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// asString2 is asString but returns the value only when it is a string; used for
// the schema_version equality check (a non-string never equals "1.0").
func asString2(v any) string { return asString(v) }

// pyStrScalar renders a scalar the way Python str() would for error messages.
func pyStrScalar(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return t
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyTypeName mirrors type(v).__name__ for YAML-loaded values.
func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case int, int64:
		return "int"
	case float64:
		return "float"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	default:
		return "object"
	}
}
