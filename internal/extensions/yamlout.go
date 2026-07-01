package extensions

import (
	"bytes"
	"sort"

	"github.com/sorins/go-speckit/internal/registrar"
	"gopkg.in/yaml.v3"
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
// default_flow_style=False, sort_keys=False, allow_unicode=True). Keys are
// emitted in the canonical order the Python config uses. Note: yaml.v3 indents
// block-sequence items under their parent key, whereas PyYAML does not — the
// same documented yaml.v3 vs PyYAML whitespace divergence used elsewhere in
// this repo.
func dumpExtensionsConfig(config map[string]any) string {
	root := registrar.NewOrderedMap()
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

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		_ = enc.Close()
		return ""
	}
	_ = enc.Close()
	return buf.String()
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
	om := registrar.NewOrderedMap()
	for _, k := range orderKeys(settings, []string{"auto_execute_hooks"}) {
		om.Set(k, toYAMLValue(settings[k]))
	}
	return om
}

func orderedHooks(val any) any {
	hooks, ok := asStringMap(val)
	if !ok {
		return toYAMLValue(val)
	}
	om := registrar.NewOrderedMap()
	names := make([]string, 0, len(hooks))
	for k := range hooks {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		list, isList := hooks[name].([]any)
		if !isList {
			om.Set(name, toYAMLValue(hooks[name]))
			continue
		}
		entries := make([]any, 0, len(list))
		for _, item := range list {
			entries = append(entries, orderedHookEntry(item))
		}
		om.Set(name, entries)
	}
	return om
}

func orderedHookEntry(item any) any {
	entry, ok := asStringMap(item)
	if !ok {
		return toYAMLValue(item)
	}
	om := registrar.NewOrderedMap()
	for _, k := range orderKeys(entry, hookEntryKeyOrder) {
		om.Set(k, toYAMLValue(entry[k]))
	}
	return om
}

// toYAMLValue recursively converts a plain Go value into a form the yaml encoder
// emits with deterministic key order: maps become registrar.OrderedMap with
// alphabetically-sorted keys, lists are converted element-wise, and scalars pass
// through unchanged.
func toYAMLValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		om := registrar.NewOrderedMap()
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
