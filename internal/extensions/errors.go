// Package extensions is a faithful Go port of
// src/specify_cli/extensions/__init__.py from the Python spec-kit CLI.
//
// It provides the extension subsystem core: manifest parsing/validation
// (ExtensionManifest), the installed-extension registry (ExtensionRegistry),
// layered configuration (ConfigManager), hook registration/execution wiring
// (HookExecutor), the catalog stack (ExtensionCatalog), and the lifecycle
// manager (ExtensionManager). The CLI command layer is ported separately.
//
// Serialization notes (consistent with the rest of this repo):
//   - The registry (.registry) is written with a Python-compatible JSON
//     encoder that preserves insertion order and escapes non-ASCII, mirroring
//     json.dump(data, indent=2).
//   - extensions.yml is written with gopkg.in/yaml.v3 (2-space indent, ordered
//     keys). yaml.v3 indents block-sequence items under their key, whereas
//     PyYAML does not; this whitespace difference is the same yaml.v3 vs PyYAML
//     divergence documented in catalogs.go / integrations/pyyaml.go.
package extensions

import (
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/catalogs"
)

// fallbackCoreCommandNames mirrors _FALLBACK_CORE_COMMAND_NAMES.
var fallbackCoreCommandNames = map[string]bool{
	"analyze":       true,
	"checklist":     true,
	"clarify":       true,
	"constitution":  true,
	"converge":      true,
	"implement":     true,
	"plan":          true,
	"specify":       true,
	"tasks":         true,
	"taskstoissues": true,
}

// extensionCommandNamePattern mirrors EXTENSION_COMMAND_NAME_PATTERN.
var extensionCommandNamePattern = regexp.MustCompile(`^speckit\.([a-z0-9-]+)\.([a-z0-9-]+)$`)

// extensionIDPattern mirrors the ^[a-z0-9-]+$ check used for extension IDs.
var extensionIDPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// validEffects mirrors VALID_EFFECTS.
var validEffects = map[string]bool{"read-only": true, "read-write": true}

// validEffectsSortedRepr is the Python repr of sorted(VALID_EFFECTS), used in a
// validation error message.
const validEffectsSortedRepr = "['read-only', 'read-write']"

// DefaultHookPriority mirrors DEFAULT_HOOK_PRIORITY.
const DefaultHookPriority = 10

// REINSTALL_COMMAND mirrors the module-level REINSTALL_COMMAND constant.
const REINSTALL_COMMAND = "uv tool install specify-cli --force --from git+https://github.com/github/spec-kit.git"

// coreCommandNames caches the discovered bundled core command names.
var coreCommandNames = loadCoreCommandNames()

// loadCoreCommandNames discovers bundled core command names from the packaged
// templates. Ports _load_core_command_names: it reads *.md stems from the
// embedded core_pack/commands directory, falling back to the baked-in set.
func loadCoreCommandNames() map[string]bool {
	entries, err := fs.ReadDir(assets.CorePack(), "commands")
	if err != nil {
		return fallbackCoreCommandNames
	}
	names := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if path.Ext(name) != ".md" {
			continue
		}
		names[strings.TrimSuffix(name, ".md")] = true
	}
	if len(names) > 0 {
		return names
	}
	return fallbackCoreCommandNames
}

// normalizePriority mirrors normalize_priority.
//
// Corrupted registry data may contain missing, non-numeric, non-positive, or
// boolean values; those fall back to the default priority.
func normalizePriority(value any, def int) int {
	if _, isBool := value.(bool); isBool {
		return def
	}
	priority, ok := pyInt(value)
	if !ok {
		return def
	}
	if priority >= 1 {
		return priority
	}
	return def
}

// coerceHookEntries mirrors coerce_hook_entries: a hook event's config is a
// single mapping or a list of mappings; both are normalized to a list.
func coerceHookEntries(hookConfig any) []any {
	if list, ok := hookConfig.([]any); ok {
		return list
	}
	return []any{hookConfig}
}

// CatalogEntry represents a single catalog entry in the catalog stack. Ports the
// dataclass CatalogEntry(BaseCatalogEntry).
type CatalogEntry = catalogs.CatalogEntry

// stripSpeckitPrefix strips a leading "speckit." prefix.
func stripSpeckitPrefix(s string) string {
	return strings.TrimPrefix(s, "speckit.")
}
