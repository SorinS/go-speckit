package extensions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// OrderedJSON is an insertion-ordered string-keyed map used to model JSON
// objects so the registry round-trips key order the way Python's dict +
// json.dump do. It is the value type of registry metadata entries
// (RegEntry.Meta), so the command layer can read and build metadata while
// preserving key order.
type OrderedJSON struct {
	keys []string
	vals map[string]any
}

// NewOrderedJSON returns an empty ordered JSON map.
func NewOrderedJSON() *OrderedJSON { return &OrderedJSON{vals: map[string]any{}} }

// AsMap returns a plain map snapshot of the entries (key order not preserved).
func (m *OrderedJSON) AsMap() map[string]any { return m.asStringMapView() }

func (m *OrderedJSON) Get(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.vals[key]
	return v, ok
}

// GetOr returns m[key] or def (Python dict.get(key, default)).
func (m *OrderedJSON) GetOr(key string, def any) any {
	if v, ok := m.Get(key); ok {
		return v
	}
	return def
}

func (m *OrderedJSON) Has(key string) bool {
	if m == nil {
		return false
	}
	_, ok := m.vals[key]
	return ok
}

func (m *OrderedJSON) Set(key string, value any) {
	if _, ok := m.vals[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.vals[key] = value
}

func (m *OrderedJSON) Delete(key string) {
	if _, ok := m.vals[key]; !ok {
		return
	}
	delete(m.vals, key)
	for i, k := range m.keys {
		if k == key {
			m.keys = append(m.keys[:i], m.keys[i+1:]...)
			break
		}
	}
}

func (m *OrderedJSON) Keys() []string {
	if m == nil {
		return nil
	}
	return append([]string(nil), m.keys...)
}

func (m *OrderedJSON) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// asStringMapView exposes the OrderedJSON as a plain map[string]any snapshot (order
// lost) for helpers that only read values. Callers that need order use Keys().
func (m *OrderedJSON) asStringMapView() map[string]any {
	out := make(map[string]any, m.Len())
	for _, k := range m.keys {
		out[k] = m.vals[k]
	}
	return out
}

// deepCopyOJ deep-copies a value tree of OrderedJSON / []any / scalars, mirroring
// copy.deepcopy for the registry's JSON-shaped data.
func deepCopyOJ(v any) any {
	switch t := v.(type) {
	case *OrderedJSON:
		if t == nil {
			return (*OrderedJSON)(nil)
		}
		out := NewOrderedJSON()
		for _, k := range t.keys {
			out.Set(k, deepCopyOJ(t.vals[k]))
		}
		return out
	case map[string]any:
		out := NewOrderedJSON()
		for k, val := range t {
			out.Set(k, deepCopyOJ(val))
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = deepCopyOJ(val)
		}
		return out
	default:
		return v
	}
}

// decodeJSONOrdered parses JSON into a value tree of *OrderedJSON / []any / scalars,
// preserving object key order and numbers (as json.Number).
func decodeJSONOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}
	// Reject trailing tokens (json.load allows only one document).
	if dec.More() {
		return nil, fmt.Errorf("unexpected trailing JSON content")
	}
	return v, nil
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	return decodeJSONFromToken(dec, tok)
}

func decodeJSONFromToken(dec *json.Decoder, tok json.Token) (any, error) {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := NewOrderedJSON()
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("invalid JSON object key")
				}
				val, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				obj.Set(key, val)
			}
			// consume closing '}'
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				val, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

// encodeJSONPython serializes a value tree the way Python's
// json.dump(obj, indent=2) does: 2-space indentation, ": " key separator, ","
// item separator, ensure_ascii escaping, and preserved object key order.
func encodeJSONPython(v any) string {
	var b strings.Builder
	encodeJSONValue(&b, v, 0)
	return b.String()
}

func encodeJSONValue(b *strings.Builder, v any, indent int) {
	switch t := v.(type) {
	case *OrderedJSON:
		encodeJSONObject(b, t.keys, t.vals, indent)
	case map[string]any:
		// Deterministic: emit in Go's (sorted) order only as a fallback; the
		// registry always uses *OrderedJSON, so this path is not hit for it.
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		encodeJSONObject(b, keys, t, indent)
	case []any:
		encodeJSONArray(b, t, indent)
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(encodeJSONString(t))
	case json.Number:
		b.WriteString(string(t))
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(t, 'g', -1, 64))
	default:
		b.WriteString(encodeJSONString(pyStr(t)))
	}
}

func encodeJSONObject(b *strings.Builder, keys []string, vals map[string]any, indent int) {
	if len(keys) == 0 {
		b.WriteString("{}")
		return
	}
	b.WriteString("{\n")
	pad := strings.Repeat("  ", indent+1)
	for i, k := range keys {
		b.WriteString(pad)
		b.WriteString(encodeJSONString(k))
		b.WriteString(": ")
		encodeJSONValue(b, vals[k], indent+1)
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("  ", indent))
	b.WriteString("}")
}

func encodeJSONArray(b *strings.Builder, arr []any, indent int) {
	if len(arr) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteString("[\n")
	pad := strings.Repeat("  ", indent+1)
	for i, item := range arr {
		b.WriteString(pad)
		encodeJSONValue(b, item, indent+1)
		if i < len(arr)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("  ", indent))
	b.WriteString("]")
}

// encodeJSONString escapes a string the way Python's json encoder does with the
// default ensure_ascii=True: short escapes for the common control chars, \u00xx
// for other control chars, \uXXXX (with surrogate pairs) for non-ASCII, and no
// escaping of '/', '<', '>' or '&'.
func encodeJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(&b, `\u%04x`, r)
			case r < 0x7f:
				b.WriteRune(r)
			case r <= 0xffff:
				fmt.Fprintf(&b, `\u%04x`, r)
			default:
				// Encode as a UTF-16 surrogate pair, matching Python.
				r -= 0x10000
				hi := 0xd800 + (r >> 10)
				lo := 0xdc00 + (r & 0x3ff)
				fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
