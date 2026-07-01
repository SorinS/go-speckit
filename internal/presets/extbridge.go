// Extension bridge.
//
// The preset subsystem depends on the sibling extension subsystem
// (src/specify_cli/extensions/__init__.py) for: the REINSTALL_COMMAND string,
// normalize_priority, the ExtensionRegistry (.registry reader), and the
// ExtensionManifest (extension.yml reader). That package has not been ported to
// Go yet, so every extension.* touchpoint is confined to this one file and
// implemented locally against the same on-disk formats Python's classes read.
// When internal/extensions lands, this file is the only place that changes:
// delegate these helpers to the real package.
//
// DEVIATION: local reimplementation of a small slice of the extensions package;
// ExtensionManifest validation here is intentionally lenient (best-effort field
// access) rather than the full schema validation Python performs.
package presets

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// defaultHookPriority ports extensions.DEFAULT_HOOK_PRIORITY.
const defaultHookPriority = 10

// reinstallCommand ports extensions.REINSTALL_COMMAND.
const reinstallCommand = "uv tool install specify-cli --force --from git+https://github.com/github/spec-kit.git"

// normalizePriority ports extensions.normalize_priority. Corrupted registry data
// (missing, non-numeric, non-positive, or boolean) falls back to def.
func normalizePriority(value any, def int) int {
	if _, ok := value.(bool); ok {
		return def
	}
	n, ok := pyIntStrict(value)
	if !ok {
		return def
	}
	if n >= 1 {
		return n
	}
	return def
}

// normalizePriorityDefault applies the DEFAULT_HOOK_PRIORITY default.
func normalizePriorityDefault(value any) int {
	return normalizePriority(value, defaultHookPriority)
}

// ---------------------------------------------------------------------------
// ExtensionRegistry (.registry reader)
// ---------------------------------------------------------------------------

// extRegistry is a minimal port of extensions.ExtensionRegistry — enough for the
// read paths the preset resolver and manager use (keys, list_by_priority).
type extRegistry struct {
	data *orderedObject
}

const extRegistryFile = ".registry"
const registrySchemaVersion = "1.0"

func newExtRegistry(extensionsDir string) *extRegistry {
	return &extRegistry{data: loadRegistryData(filepath.Join(extensionsDir, extRegistryFile), "extensions")}
}

// loadRegistryData reads a JSON registry file, normalizing corrupted shapes to a
// fresh {schema_version, <entriesKey>: {}} object (mirrors the Python _load).
func loadRegistryData(registryPath, entriesKey string) *orderedObject {
	fresh := func() *orderedObject {
		o := newOrderedObject()
		o.Set("schema_version", registrySchemaVersion)
		o.Set(entriesKey, newOrderedObject())
		return o
	}
	raw, err := os.ReadFile(registryPath)
	if err != nil {
		return fresh()
	}
	decoded, err := decodeOrdered(raw)
	if err != nil {
		return fresh()
	}
	obj, ok := decoded.(*orderedObject)
	if !ok {
		return fresh()
	}
	if _, ok := obj.GetOr(entriesKey, nil).(*orderedObject); !ok {
		obj.Set(entriesKey, newOrderedObject())
	}
	return obj
}

func (r *extRegistry) entries() *orderedObject {
	if o, ok := r.data.GetOr("extensions", nil).(*orderedObject); ok {
		return o
	}
	return newOrderedObject()
}

// keys ports ExtensionRegistry.keys — all extension IDs, including corrupted
// entries.
func (r *extRegistry) keys() map[string]bool {
	out := map[string]bool{}
	for _, k := range r.entries().Keys() {
		out[k] = true
	}
	return out
}

// registryEntry is one (id, metadata) pair from a registry list_by_priority.
type registryEntry struct {
	ID   string
	Meta *orderedObject
}

// listByPriority ports ExtensionRegistry.list_by_priority.
func (r *extRegistry) listByPriority(includeDisabled bool) []registryEntry {
	return registryListByPriority(r.entries(), includeDisabled)
}

// registryListByPriority is the shared list_by_priority body used by both the
// extension registry and the preset registry: skip non-dict and (unless asked)
// disabled entries, normalize priority, then sort by (priority, id).
func registryListByPriority(entries *orderedObject, includeDisabled bool) []registryEntry {
	type sortable struct {
		id       string
		meta     *orderedObject
		priority int
	}
	var items []sortable
	for _, id := range entries.Keys() {
		meta, ok := entries.GetOr(id, nil).(*orderedObject)
		if !ok {
			continue
		}
		if !includeDisabled && !pyBool(meta.GetOr("enabled", true)) {
			continue
		}
		metaCopy := deepCopyOrdered(meta).(*orderedObject)
		p := normalizePriority(metaCopy.GetOr("priority", 10), defaultHookPriority)
		metaCopy.Set("priority", p)
		items = append(items, sortable{id: id, meta: metaCopy, priority: p})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].priority != items[j].priority {
			return items[i].priority < items[j].priority
		}
		return items[i].id < items[j].id
	})
	out := make([]registryEntry, len(items))
	for i, it := range items {
		out[i] = registryEntry{ID: it.id, Meta: it.meta}
	}
	return out
}

// ---------------------------------------------------------------------------
// ExtensionManifest (extension.yml reader)
// ---------------------------------------------------------------------------

// extManifest is a minimal port of extensions.ExtensionManifest exposing the
// two accessors the preset code uses: id and commands.
type extManifest struct {
	data map[string]any
}

// loadExtManifest reads and lightly validates an extension.yml. It returns an
// error (skipped by callers, as they catch ValidationError) when the file is
// missing/unreadable or its root is not a mapping.
func loadExtManifest(manifestPath string) (*extManifest, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, newPresetError("Manifest not found: " + manifestPath)
	}
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, newPresetError("Invalid YAML in " + manifestPath)
	}
	m, ok := normalizeYAML(doc).(map[string]any)
	if !ok {
		return nil, newPresetError("Manifest must be a YAML mapping: " + manifestPath)
	}
	return &extManifest{data: m}, nil
}

// ID ports ExtensionManifest.id.
func (m *extManifest) ID() string {
	if ext, ok := m.data["extension"].(map[string]any); ok {
		return asString(ext["id"])
	}
	return ""
}

// commands ports ExtensionManifest.commands: provides.commands as a list of
// mappings (non-mapping entries preserved as-is are skipped by callers).
func (m *extManifest) commands() []map[string]any {
	provides, ok := m.data["provides"].(map[string]any)
	if !ok {
		return nil
	}
	list, ok := provides["commands"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		if cm, ok := c.(map[string]any); ok {
			out = append(out, cm)
		}
	}
	return out
}

// normalizeYAML converts yaml.v3's map[string]interface{} / []interface{} tree
// into map[string]any/[]any with string keys, matching yaml.safe_load's shapes.
func normalizeYAML(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = normalizeYAML(vv)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[keyString(k)] = normalizeYAML(vv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = normalizeYAML(t[i])
		}
		return out
	default:
		return v
	}
}

func keyString(k any) string {
	if s, ok := k.(string); ok {
		return s
	}
	return asString(k)
}

// stringListField extracts a []string from a mapping field, mirroring Python's
// tolerant "for alias in tmpl.get("aliases", []) if isinstance(alias, str)".
func stringListField(m map[string]any, key string) []string {
	list, ok := m[key].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// hasAny reports whether the string has any of the given prefixes.
func hasPrefixAny(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
