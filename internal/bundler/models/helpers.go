package models

import (
	"fmt"
	"strconv"
	"strings"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	"github.com/sorins/go-speckit/internal/registrar"
)

// newErr is the single coupling point to the sibling bundler package's error
// type. Every actionable error raised by the models flows through here, so the
// assembled CLI can catch a BundlerError and print one clean stderr line
// (Constitution Principle V). If the sibling names its constructor differently,
// this is the only line that needs to change.
func newErr(msg string) error {
	return bundler.NewError(msg)
}

// pyStr mirrors Python's “str(value)“ for the scalar/container shapes that
// come out of a YAML/JSON decode. It is used to reproduce the pervasive
// “str(data.get(...))“ coercions byte-for-byte in error messages and coerced
// fields.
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
	case int8:
		return strconv.FormatInt(int64(t), 10)
	case int16:
		return strconv.FormatInt(int64(t), 10)
	case int32:
		return strconv.FormatInt(int64(t), 10)
	case int64:
		return strconv.FormatInt(t, 10)
	case uint:
		return strconv.FormatUint(uint64(t), 10)
	case uint8:
		return strconv.FormatUint(uint64(t), 10)
	case uint16:
		return strconv.FormatUint(uint64(t), 10)
	case uint32:
		return strconv.FormatUint(uint64(t), 10)
	case uint64:
		return strconv.FormatUint(t, 10)
	case float32:
		return pyFloatStr(float64(t))
	case float64:
		return pyFloatStr(t)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// pyFloatStr approximates Python's “str(float)“: integral values render with a
// trailing “.0“ (Python “str(1.0) == "1.0"“), unlike Go's default float
// formatting.
func pyFloatStr(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") { // no fraction/exponent/inf/nan
		s += ".0"
	}
	return s
}

// pyRepr mirrors Python's “repr(value)“ (the “{value!r}“ conversion) for the
// shapes that can appear in a decoded catalog/manifest/records payload. Only the
// error paths use it, but the exact text must match Python's output.
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return pyStrRepr(t)
	case float32:
		return pyFloatStr(float64(t))
	case float64:
		return pyFloatStr(t)
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		parts := make([]string, 0, len(t))
		for k, val := range t {
			parts = append(parts, pyStrRepr(k)+": "+pyRepr(val))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return pyStr(v)
	}
}

// pyStrRepr reproduces Python's “repr“ of a “str“: single quotes by default,
// switching to double quotes when the value contains a single (but no double)
// quote, with the standard backslash escapes.
func pyStrRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString("\\\\")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(fmt.Sprintf("\\x%02x", r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// pyTruthy mirrors Python truthiness for decoded values, used to reproduce the
// “x or default“ and “if data.get(...)“ idioms.
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int8:
		return t != 0
	case int16:
		return t != 0
	case int32:
		return t != 0
	case int64:
		return t != 0
	case uint:
		return t != 0
	case uint8:
		return t != 0
	case uint16:
		return t != 0
	case uint32:
		return t != 0
	case uint64:
		return t != 0
	case float32:
		return t != 0
	case float64:
		return t != 0
	case []any:
		return len(t) > 0
	case *registrar.OrderedMap:
		return t.Len() > 0
	case map[string]any:
		return len(t) > 0
	case map[any]any:
		return len(t) > 0
	default:
		return true
	}
}

// asStringMap mirrors Python's “isinstance(value, dict)“. It accepts the map
// shapes a YAML/JSON decode can yield — including the order-preserving
// *registrar.OrderedMap that lib.LoadYAML / lib.LoadsJSON return — and
// normalises non-string keys with pyStr (as “str(key)“ would).
func asStringMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case *registrar.OrderedMap:
		out := make(map[string]any, m.Len())
		for _, k := range m.Keys() {
			val, _ := m.Get(k)
			out[k] = val
		}
		return out, true
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[pyStr(k)] = val
		}
		return out, true
	default:
		return nil, false
	}
}

// asList mirrors Python's “isinstance(value, list)“ for decoded payloads.
func asList(v any) ([]any, bool) {
	switch l := v.(type) {
	case []any:
		return l, true
	default:
		return nil, false
	}
}

// getStr reproduces “str(data.get(key, "")).strip()“: a missing key yields the
// “""“ default, while a present-but-null value becomes “"None"“ (Python
// “str(None)“) before stripping.
func getStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	return strings.TrimSpace(pyStr(v))
}

// getStrOptional reproduces “str(data[key]) if data.get(key) else None“
// (no strip): nil unless the value is Python-truthy.
func getStrOptional(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || !pyTruthy(v) {
		return nil
	}
	s := pyStr(v)
	return &s
}

// getStrOptionalStrip reproduces “str(data[key]).strip() if data.get(key) else
// None“: nil unless truthy, stripped otherwise.
func getStrOptionalStrip(m map[string]any, key string) *string {
	v, ok := m[key]
	if !ok || !pyTruthy(v) {
		return nil
	}
	s := strings.TrimSpace(pyStr(v))
	return &s
}

// pyIntValue mirrors “not isinstance(v, bool) and isinstance(v, (int, str))“
// followed by “int(v)“: it returns the integer value and true only when Python
// would have accepted the value as an integer priority. Booleans and floats are
// rejected (matching the isinstance guard), integer-valued json.Number literals
// and decimal strings are accepted.
func pyIntValue(raw any) (int, bool) {
	switch v := raw.(type) {
	case bool:
		return 0, false
	case int:
		return v, true
	case int8:
		return int(v), true
	case int16:
		return int(v), true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case uint:
		return int(v), true
	case uint8:
		return int(v), true
	case uint16:
		return int(v), true
	case uint32:
		return int(v), true
	case uint64:
		return int(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, false
		}
		return n, true
	case interface{ String() string }:
		// json.Number (and anything json.Decoder with UseNumber() yields).
		// A literal with a fraction/exponent is a Python float -> rejected.
		lit := v.String()
		if strings.ContainsAny(lit, ".eE") {
			return 0, false
		}
		n, err := strconv.Atoi(strings.TrimSpace(lit))
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		// float32/float64 and any other type: Python's isinstance rejects it.
		return 0, false
	}
}
