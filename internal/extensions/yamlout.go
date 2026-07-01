package extensions

import (
	"sort"

	"github.com/sorins/go-speckit/internal/pyyaml"
)

// hookEntryKeyOrder is the canonical key order for a registered hook entry, as
// produced by HookExecutor.register_hooks.
var hookEntryKeyOrder = []string{
	"extension", "command", "enabled", "optional",
	"priority", "prompt", "description", "condition",
}

// dumpExtensionsConfig serializes the extensions.yml config with ordered keys.
//
// It mirrors HookExecutor.save_project_config's yaml.dump(config,
// default_flow_style=False, sort_keys=False, allow_unicode=True). Hook events
// are emitted in config declaration order (Python dict insertion order); entry
// keys follow the canonical register_hooks order. Emission goes through
// internal/pyyaml, whose block emitter matches PyYAML byte-for-byte (yaml.v3
// diverges on block-sequence indentation and empty-string quoting).
func dumpExtensionsConfig(config map[string]any) (string, error) {
	root := pyyaml.NewMap()
	for _, key := range orderKeys(config, []string{"installed", "settings", "hooks"}) {
		val := config[key]
		switch key {
		case "settings":
			root.Set(key, orderedSettings(val))
		case "hooks":
			root.Set(key, orderedHooks(val))
		default:
			root.Set(key, toYAMLValue(val))
		}
	}
	return pyyaml.SafeDump(root)
}

// orderKeys returns the keys of m in the given preferred order first, followed
// by any remaining keys sorted alphabetically.
func orderKeys(m map[string]any, preferred []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, k := range preferred {
		if _, ok := m[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	rest := []string{}
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func orderedSettings(val any) any {
	settings, ok := asStringMap(val)
	if !ok {
		return toYAMLValue(val)
	}
	om := pyyaml.NewMap()
	for _, k := range orderKeys(settings, []string{"auto_execute_hooks"}) {
		om.Set(k, toYAMLValue(settings[k]))
	}
	return om
}

// orderedHooks builds the ordered hooks mapping for emission. It accepts the
// ordered *pyyaml.Map stored in config (preserving event declaration order) and
// falls back to sorted keys for a plain map (defensive).
func orderedHooks(val any) any {
	om := pyyaml.NewMap()
	switch hooks := val.(type) {
	case *pyyaml.Map:
		for _, name := range hooks.Keys() {
			v, _ := hooks.Get(name)
			om.Set(name, orderedHookList(v))
		}
	default:
		m, ok := asStringMap(val)
		if !ok {
			return toYAMLValue(val)
		}
		names := make([]string, 0, len(m))
		for k := range m {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			om.Set(name, orderedHookList(m[name]))
		}
	}
	return om
}

// orderedHookList converts an event's hook list into a []any of ordered entries.
func orderedHookList(v any) any {
	list, isList := v.([]any)
	if !isList {
		return toYAMLValue(v)
	}
	entries := make([]any, 0, len(list))
	for _, item := range list {
		entries = append(entries, orderedHookEntry(item))
	}
	return entries
}

func orderedHookEntry(item any) any {
	entry, ok := asStringMap(item)
	if !ok {
		return toYAMLValue(item)
	}
	om := pyyaml.NewMap()
	for _, k := range orderKeys(entry, hookEntryKeyOrder) {
		om.Set(k, toYAMLValue(entry[k]))
	}
	return om
}

// toYAMLValue recursively converts a plain Go value into a form the pyyaml
// emitter renders deterministically: maps become *pyyaml.Map with
// alphabetically-sorted keys, lists are converted element-wise, and scalars pass
// through unchanged.
func toYAMLValue(v any) any {
	switch t := v.(type) {
	case *pyyaml.Map:
		return t
	case map[string]any:
		om := pyyaml.NewMap()
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			om.Set(k, toYAMLValue(t[k]))
		}
		return om
	case map[any]any:
		m, _ := asStringMap(t)
		return toYAMLValue(m)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = toYAMLValue(t[i])
		}
		return out
	default:
		return v
	}
}
