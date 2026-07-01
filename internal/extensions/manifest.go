package extensions

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/util"
	"gopkg.in/yaml.v3"
)

// manifestSchemaVersion mirrors ExtensionManifest.SCHEMA_VERSION.
const manifestSchemaVersion = "1.0"

// manifestRequiredFields mirrors ExtensionManifest.REQUIRED_FIELDS.
var manifestRequiredFields = []string{"schema_version", "extension", "requires", "provides"}

// pep440ValidationRE mirrors packaging.version.Version's accepted grammar
// closely enough to reproduce the InvalidVersion → ValidationError branch. It is
// the same pattern used by util/version.go's parser.
var pep440ValidationRE = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?([-_.]?dev[-_.]?\d*)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

// ExtensionManifest represents and validates an extension manifest
// (extension.yml). Ports the Python ExtensionManifest.
type ExtensionManifest struct {
	Path     string
	Warnings []string
	data     map[string]any
	// hookOrder records the declaration order of the top-level "hooks" mapping
	// keys as they appear in extension.yml. Go maps are unordered, so this is
	// captured from the parse tree to reproduce Python's insertion-ordered
	// manifest.hooks.items() iteration in HookExecutor.register_hooks.
	hookOrder []string
}

// NewExtensionManifest loads and validates an extension manifest. Ports
// ExtensionManifest.__init__. It returns a *ValidationError on failure.
func NewExtensionManifest(manifestPath string) (*ExtensionManifest, error) {
	m := &ExtensionManifest{Path: manifestPath, Warnings: []string{}}
	data, err := m.loadYAML(manifestPath)
	if err != nil {
		return nil, err
	}
	m.data = data
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// loadYAML loads the manifest YAML safely. Ports ExtensionManifest._load_yaml.
func (m *ExtensionManifest) loadYAML(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, NewValidationError(fmt.Sprintf("Manifest not found: %s", path))
		}
		return nil, NewValidationError(fmt.Sprintf("Could not read manifest %s: %s", path, err))
	}
	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return nil, NewValidationError(fmt.Sprintf("Invalid YAML in %s: %s", path, err))
	}
	m.hookOrder = topMappingKeyOrder(raw, "hooks")
	parsed = normalizeYAML(parsed)
	data, ok := parsed.(map[string]any)
	if !ok {
		return nil, NewValidationError(fmt.Sprintf(
			"Manifest must be a YAML mapping, got %s: %s", pyTypeName(parsed), path))
	}
	return data, nil
}

// validate validates manifest structure and required fields. Ports
// ExtensionManifest._validate.
func (m *ExtensionManifest) validate() error {
	data := m.data

	// Required top-level fields.
	for _, field := range manifestRequiredFields {
		if _, ok := data[field]; !ok {
			return NewValidationError("Missing required field: " + field)
		}
	}

	// Schema version.
	if pyStr(data["schema_version"]) != manifestSchemaVersion {
		return NewValidationError(fmt.Sprintf(
			"Unsupported schema version: %s (expected %s)",
			pyStr(data["schema_version"]), manifestSchemaVersion))
	}

	// Extension metadata.
	ext, _ := asStringMap(data["extension"])
	if ext == nil {
		ext = map[string]any{}
	}
	for _, field := range []string{"id", "name", "version", "description"} {
		if _, ok := ext[field]; !ok {
			return NewValidationError("Missing extension." + field)
		}
	}

	// Extension ID format.
	idStr, idIsStr := ext["id"].(string)
	if !idIsStr || !extensionIDPattern.MatchString(idStr) {
		return NewValidationError(fmt.Sprintf(
			"Invalid extension ID '%s': must be lowercase alphanumeric with hyphens only",
			pyStr(ext["id"])))
	}

	// Semantic version.
	verStr, verIsStr := ext["version"].(string)
	if !verIsStr || !pep440ValidationRE.MatchString(strings.ToLower(strings.TrimSpace(verStr))) {
		return NewValidationError("Invalid version: " + pyStr(ext["version"]))
	}

	// Optional category.
	if catVal, ok := ext["category"]; ok {
		catStr, isStr := catVal.(string)
		if !isStr || strings.TrimSpace(catStr) == "" {
			return NewValidationError("Invalid extension.category: must be a non-empty string")
		}
	}

	// Optional effect.
	if effVal, ok := ext["effect"]; ok {
		effStr, isStr := effVal.(string)
		if !isStr || !validEffects[effStr] {
			return NewValidationError(fmt.Sprintf(
				"Invalid extension.effect '%s': must be one of %s",
				pyStr(getOr(ext, "effect", nil)), validEffectsSortedRepr))
		}
	}

	// Requires section.
	requires, _ := asStringMap(data["requires"])
	if requires == nil {
		requires = map[string]any{}
	}
	if _, ok := requires["speckit_version"]; !ok {
		return NewValidationError("Missing requires.speckit_version")
	}

	// Provides section.
	provides, _ := asStringMap(data["provides"])
	if provides == nil {
		provides = map[string]any{}
	}
	commandsVal, hasCommandsKey := provides["commands"]
	if !hasCommandsKey {
		commandsVal = []any{}
	}
	hooksVal, hasHooksKey := data["hooks"]

	commands, commandsIsList := commandsVal.([]any)
	if hasCommandsKey && !commandsIsList {
		return NewValidationError("Invalid provides.commands: expected a list")
	}
	var hooks map[string]any
	if hasHooksKey {
		var hooksIsMap bool
		hooks, hooksIsMap = asStringMap(hooksVal)
		if !hooksIsMap {
			return NewValidationError("Invalid hooks: expected a mapping")
		}
	}

	hasCommands := pyBool(commandsVal)
	hasHooks := pyBool(hooksVal)
	if !hasCommands && !hasHooks {
		return NewValidationError("Extension must provide at least one command or hook")
	}

	// Validate hook values (if present).
	if len(hooks) > 0 {
		for hookName, hookConfig := range hooks {
			if list, isList := hookConfig.([]any); isList && len(list) == 0 {
				return NewValidationError(fmt.Sprintf(
					"Invalid hook '%s': list must contain at least one entry", hookName))
			}
			for _, entryVal := range coerceHookEntries(hookConfig) {
				entry, isMap := asStringMap(entryVal)
				if !isMap {
					return NewValidationError(fmt.Sprintf(
						"Invalid hook '%s': expected a mapping or list of mappings", hookName))
				}
				if !pyBool(getOr(entry, "command", nil)) {
					return NewValidationError(fmt.Sprintf(
						"Hook '%s' missing required 'command' field", hookName))
				}
				if pri, ok := entry["priority"]; ok {
					_, isBool := pri.(bool)
					priInt, isInt := asPlainInt(pri)
					if isBool || !isInt {
						return NewValidationError(fmt.Sprintf(
							"Hook '%s' has invalid 'priority': must be an integer", hookName))
					}
					if priInt < 1 {
						return NewValidationError(fmt.Sprintf(
							"Hook '%s' has invalid 'priority': must be >= 1", hookName))
					}
				}
			}
		}
	}

	// Validate commands; track renames so hook references can be rewritten.
	renameMap := map[string]string{}
	for _, cmdVal := range commands {
		cmd, isMap := asStringMap(cmdVal)
		if !isMap {
			return NewValidationError("Each command entry in 'provides.commands' must be a mapping")
		}
		_, hasName := cmd["name"]
		_, hasFile := cmd["file"]
		if !hasName || !hasFile {
			return NewValidationError("Command missing 'name' or 'file'")
		}

		cmdFile := cmd["file"]
		if reason := util.RelativeExtensionPathViolation(cmdFile); reason != "" {
			var label string
			if fileStr, isStr := cmdFile.(string); isStr {
				label = "'" + fileStr + "'"
			} else {
				label = fmt.Sprintf("for command '%s'", pyStr(getOr(cmd, "name", nil)))
			}
			return NewValidationError(fmt.Sprintf("Invalid command 'file' %s: %s", label, reason))
		}

		nameStr, nameIsStr := cmd["name"].(string)
		if !nameIsStr || !extensionCommandNamePattern.MatchString(nameStr) {
			corrected := tryCorrectCommandName(nameStr, nameIsStr, idStr)
			if corrected != "" {
				m.Warnings = append(m.Warnings, fmt.Sprintf(
					"Command name '%s' does not follow the required pattern "+
						"'speckit.{extension}.{command}'. Registering as '%s'. "+
						"The extension author should update the manifest to use this name.",
					pyStr(cmd["name"]), corrected))
				renameMap[nameStr] = corrected
				cmd["name"] = corrected
			} else {
				return NewValidationError(fmt.Sprintf(
					"Invalid command name '%s': must follow pattern 'speckit.{extension}.{command}'",
					pyStr(cmd["name"])))
			}
		}

		aliasesVal, hasAliases := cmd["aliases"]
		if !hasAliases || aliasesVal == nil {
			cmd["aliases"] = []any{}
			aliasesVal = []any{}
		}
		aliases, aliasesIsList := aliasesVal.([]any)
		if !aliasesIsList {
			return NewValidationError(fmt.Sprintf(
				"Aliases for command '%s' must be a list", pyStr(cmd["name"])))
		}
		for _, alias := range aliases {
			if _, isStr := alias.(string); !isStr {
				return NewValidationError(fmt.Sprintf(
					"Aliases for command '%s' must be strings", pyStr(cmd["name"])))
			}
		}
	}

	// Rewrite hook command references that pointed at a renamed command or an
	// alias-form ref (ext.cmd → speckit.ext.cmd).
	for hookName, hookData := range hooks {
		for _, entryVal := range coerceHookEntries(hookData) {
			entry, isMap := asStringMap(entryVal)
			if !isMap {
				return NewValidationError(fmt.Sprintf(
					"Hook '%s' must be a mapping or list of mappings, got %s",
					hookName, pyTypeName(entryVal)))
			}
			commandRef, isStr := entry["command"].(string)
			if !isStr {
				continue
			}
			afterRename := commandRef
			if r, ok := renameMap[commandRef]; ok {
				afterRename = r
			}
			parts := strings.Split(afterRename, ".")
			finalRef := afterRename
			if len(parts) == 2 && parts[0] == idStr {
				finalRef = fmt.Sprintf("speckit.%s.%s", idStr, parts[1])
			}
			if finalRef != commandRef {
				entry["command"] = finalRef
				m.Warnings = append(m.Warnings, fmt.Sprintf(
					"Hook '%s' referenced command '%s'; updated to canonical form '%s'. "+
						"The extension author should update the manifest.",
					hookName, commandRef, finalRef))
			}
		}
	}

	return nil
}

// asPlainInt reports whether v is a plain integer value (int/int64, or a
// json.Number/float that is integral). It mirrors Python isinstance(v, int)
// after the bool guard for the hook priority check.
func asPlainInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	default:
		return 0, false
	}
}

// tryCorrectCommandName ports ExtensionManifest._try_correct_command_name. It
// returns the corrected name or "" when no safe correction is possible.
func tryCorrectCommandName(name string, nameIsStr bool, extID string) string {
	if !nameIsStr {
		return ""
	}
	parts := strings.Split(name, ".")
	if len(parts) == 2 {
		if parts[0] == "speckit" || parts[0] == extID {
			candidate := fmt.Sprintf("speckit.%s.%s", extID, parts[1])
			if extensionCommandNamePattern.MatchString(candidate) {
				return candidate
			}
		}
	}
	return ""
}

// ID returns the extension ID. Ports ExtensionManifest.id.
func (m *ExtensionManifest) ID() string { return m.extField("id") }

// Name returns the extension name. Ports ExtensionManifest.name.
func (m *ExtensionManifest) Name() string { return m.extField("name") }

// Version returns the extension version. Ports ExtensionManifest.version.
func (m *ExtensionManifest) Version() string { return m.extField("version") }

// Description returns the extension description. Ports ExtensionManifest.description.
func (m *ExtensionManifest) Description() string { return m.extField("description") }

// Category returns the extension category, or "" when unset. Ports
// ExtensionManifest.category.
func (m *ExtensionManifest) Category() string { return m.extField("category") }

// Effect returns the extension effect, or "" when unset. Ports
// ExtensionManifest.effect.
func (m *ExtensionManifest) Effect() string { return m.extField("effect") }

func (m *ExtensionManifest) extField(key string) string {
	ext, _ := asStringMap(m.data["extension"])
	if ext == nil {
		return ""
	}
	if v, ok := ext[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		return pyStr(v)
	}
	return ""
}

// RequiresSpeckitVersion returns the required spec-kit version range. Ports
// ExtensionManifest.requires_speckit_version.
func (m *ExtensionManifest) RequiresSpeckitVersion() string {
	requires, _ := asStringMap(m.data["requires"])
	if requires == nil {
		return ""
	}
	if v, ok := requires["speckit_version"]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		return pyStr(v)
	}
	return ""
}

// Commands returns the list of provided commands (each a map[string]any). Ports
// ExtensionManifest.commands.
func (m *ExtensionManifest) Commands() []map[string]any {
	provides, _ := asStringMap(m.data["provides"])
	if provides == nil {
		return nil
	}
	list, _ := provides["commands"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		if cm, ok := asStringMap(c); ok {
			out = append(out, cm)
		}
	}
	return out
}

// Hooks returns the hook definitions mapping. Ports ExtensionManifest.hooks.
func (m *ExtensionManifest) Hooks() map[string]any {
	hooks, ok := asStringMap(m.data["hooks"])
	if !ok {
		return map[string]any{}
	}
	return hooks
}

// HookOrder returns the hook event names in extension.yml declaration order.
// It reproduces iteration over Python's insertion-ordered manifest.hooks dict.
// Any event present in the hooks mapping but missing from the captured order
// (should not happen in practice) is appended in sorted order for determinism.
func (m *ExtensionManifest) HookOrder() []string {
	hooks := m.Hooks()
	out := make([]string, 0, len(hooks))
	seen := map[string]bool{}
	for _, k := range m.hookOrder {
		if _, ok := hooks[k]; ok && !seen[k] {
			out = append(out, k)
			seen[k] = true
		}
	}
	rest := make([]string, 0)
	for k := range hooks {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// topMappingKeyOrder parses raw YAML and returns the ordered keys of the
// top-level mapping value stored under key. It returns nil when the document is
// not a mapping or the key is absent or not a mapping.
func topMappingKeyOrder(raw []byte, key string) []string {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != key {
			continue
		}
		val := root.Content[i+1]
		if val.Kind != yaml.MappingNode {
			return nil
		}
		order := make([]string, 0, len(val.Content)/2)
		for j := 0; j+1 < len(val.Content); j += 2 {
			order = append(order, val.Content[j].Value)
		}
		return order
	}
	return nil
}

// GetHash returns the SHA256 hash of the manifest file. Ports
// ExtensionManifest.get_hash: "sha256:{hexdigest}".
func (m *ExtensionManifest) GetHash() (string, error) {
	raw, err := os.ReadFile(m.Path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("sha256:%x", sum), nil
}
