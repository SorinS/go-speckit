package extensions

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// asStringMap normalizes a decoded mapping to map[string]any. The second result
// is false for non-mapping values (Python isinstance(v, dict) == False).
func asStringMap(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[pyStr(k)] = val
		}
		return m, true
	default:
		return nil, false
	}
}

// normalizeYAML recursively converts map[any]any to map[string]any so the rest
// of the code can assume string-keyed maps, matching PyYAML's dict shape.
func normalizeYAML(v any) any {
	switch t := v.(type) {
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[pyStr(k)] = normalizeYAML(val)
		}
		return m
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[k] = normalizeYAML(val)
		}
		return m
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = normalizeYAML(val)
		}
		return out
	default:
		return v
	}
}

// getOr returns m[key] when present (even if nil), otherwise def. Mirrors
// Python dict.get(key, default).
func getOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// pyStr mirrors Python str(v) for the scalar types produced by a YAML/JSON load.
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case json.Number:
		return string(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyTypeName mirrors Python type(v).__name__ for loaded values.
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
	case map[string]any, map[any]any:
		return "dict"
	default:
		return "object"
	}
}

// pyInt mirrors Python int(v): passthrough for ints, truncation toward zero for
// floats, and base-10 parsing for strings. The second result is false when
// int(v) would raise (TypeError/ValueError). Callers guard bool separately.
func pyInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case json.Number:
		return pyIntFromString(string(t))
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		return pyIntFromString(t)
	default:
		return 0, false
	}
}

// pyIntFromString mirrors int(str): base-10 parse, allowing surrounding
// whitespace and underscore separators, and truncating a float literal toward
// zero the way int(float(s)) would only when the string is a plain integer.
func pyIntFromString(s string) (int, bool) {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "_", "")
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// pyBool mirrors Python bool(v) truthiness.
func pyBool(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case json.Number:
		return t != "" && t != "0" && t != "0.0"
	case []any:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	case map[any]any:
		return len(t) != 0
	default:
		return true
	}
}

// getBoolOr returns m[key] as a bool with Python truthiness semantics only when
// the value is an actual bool; otherwise it applies meta.get(key, def) where a
// present non-bool uses its truthiness. It mirrors metadata.get("enabled", True)
// style reads used throughout the manager.
func getBoolOr(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok {
		return def
	}
	return pyBool(v)
}
