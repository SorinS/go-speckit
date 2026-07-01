// Byte-faithful JSON model and emitter for the integration catalog cache files.
//
// The cache files (catalog-<hash>.json and catalog-<hash>-metadata.json) are
// written by Python with json.dump(..., indent=2). To keep those bytes identical
// this file re-ports the ordered JSON object + Python-faithful dumper from
// internal/workflows/catalog.go (those helpers are unexported there, so they are
// copied here rather than imported). See pyDump below.
package intcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Ordered JSON model
// ---------------------------------------------------------------------------

// orderedObject is an insertion-ordered JSON object. It preserves key order on
// decode (json.load) and re-encode (json.dump), which is required for the
// byte-faithful round-trip of the cache files and for the deterministic
// iteration order Python's dicts guarantee.
type orderedObject struct {
	keys   []string
	values map[string]any
	// nonMappingRoot holds a non-mapping YAML document root (e.g. a list or
	// scalar) so the descriptor validator can report its Python type name. It is
	// nil for genuine mappings.
	nonMappingRoot any
}

func newOrderedObject() *orderedObject {
	return &orderedObject{values: map[string]any{}}
}

func (o *orderedObject) Get(k string) (any, bool) {
	v, ok := o.values[k]
	return v, ok
}

func (o *orderedObject) Has(k string) bool {
	_, ok := o.values[k]
	return ok
}

func (o *orderedObject) Set(k string, v any) {
	if _, ok := o.values[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.values[k] = v
}

func (o *orderedObject) Keys() []string { return o.keys }

// decodeOrdered decodes JSON preserving object key order. Objects become
// *orderedObject, arrays []any, and scalars string/bool/nil/json.Number. It
// rejects trailing data, mirroring json.load's whole-document requirement.
func decodeOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrderedValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid JSON: trailing data")
	}
	return v, nil
}

func decodeOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			obj := newOrderedObject()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				obj.Set(key, val)
			}
			if _, err := dec.Token(); err != nil { // consume '}'
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil { // consume ']'
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

// orderedToMap converts an *orderedObject tree back into plain Go maps/slices
// for return to callers that only read the data.
func orderedToMap(o *orderedObject) map[string]any {
	m := make(map[string]any, len(o.keys))
	for _, k := range o.keys {
		m[k] = orderedToGo(o.values[k])
	}
	return m
}

func orderedToGo(v any) any {
	switch t := v.(type) {
	case *orderedObject:
		return orderedToMap(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = orderedToGo(e)
		}
		return out
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// Python-faithful JSON dump
// ---------------------------------------------------------------------------

// pyDump serializes v the way Python's json.dump does: ensure_ascii escaping of
// non-ASCII to \uXXXX, no escaping of <>&, and no trailing newline. With
// indent > 0 it pretty-prints (item separator ",", key separator ": ").
func pyDump(v any, indent int) []byte {
	var buf bytes.Buffer
	pyEncode(&buf, v, indent, 0)
	return buf.Bytes()
}

func pyPad(buf *bytes.Buffer, indent, level int) {
	if indent > 0 {
		buf.WriteByte('\n')
		for i := 0; i < indent*level; i++ {
			buf.WriteByte(' ')
		}
	}
}

func pyEncode(buf *bytes.Buffer, v any, indent, level int) {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case string:
		pyEncodeString(buf, t)
	case json.Number:
		buf.WriteString(string(t))
	case int:
		buf.WriteString(strconv.Itoa(t))
	case int64:
		buf.WriteString(strconv.FormatInt(t, 10))
	case float64:
		buf.WriteString(pyFloatRepr(t))
	case *orderedObject:
		pyEncodeObject(buf, t.keys, func(k string) any { v, _ := t.Get(k); return v }, indent, level)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pyEncodeObject(buf, keys, func(k string) any { return t[k] }, indent, level)
	case []any:
		pyEncodeArray(buf, t, indent, level)
	default:
		b, _ := json.Marshal(t)
		buf.Write(b)
	}
}

func pyEncodeObject(buf *bytes.Buffer, keys []string, get func(string) any, indent, level int) {
	if len(keys) == 0 {
		buf.WriteString("{}")
		return
	}
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			if indent > 0 {
				buf.WriteByte(',')
			} else {
				buf.WriteString(", ")
			}
		}
		pyPad(buf, indent, level+1)
		pyEncodeString(buf, k)
		buf.WriteString(": ")
		pyEncode(buf, get(k), indent, level+1)
	}
	pyPad(buf, indent, level)
	buf.WriteByte('}')
}

func pyEncodeArray(buf *bytes.Buffer, arr []any, indent, level int) {
	if len(arr) == 0 {
		buf.WriteString("[]")
		return
	}
	buf.WriteByte('[')
	for i, e := range arr {
		if i > 0 {
			if indent > 0 {
				buf.WriteByte(',')
			} else {
				buf.WriteString(", ")
			}
		}
		pyPad(buf, indent, level+1)
		pyEncode(buf, e, indent, level+1)
	}
	pyPad(buf, indent, level)
	buf.WriteByte(']')
}

// pyEncodeString writes s as a JSON string using Python's ensure_ascii=True
// escaping: short escapes for \" \\ \b \f \n \r \t, \u00xx for other control
// chars, and \uXXXX (with surrogate pairs) for all non-ASCII. It does NOT
// escape <, >, or & (unlike Go's default encoder).
func pyEncodeString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		default:
			if r < 0x20 || r > 0x7e {
				if r > 0xffff {
					r -= 0x10000
					hi := 0xd800 + (r >> 10)
					lo := 0xdc00 + (r & 0x3ff)
					fmt.Fprintf(buf, `\u%04x\u%04x`, hi, lo)
				} else {
					fmt.Fprintf(buf, `\u%04x`, r)
				}
			} else {
				buf.WriteRune(r)
			}
		}
	}
	buf.WriteByte('"')
}

// pyFloatRepr formats a float the way Python's repr / json.dump does.
func pyFloatRepr(f float64) string {
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}

	s := strconv.FormatFloat(f, 'e', -1, 64)
	neg := ""
	if s[0] == '-' {
		neg = "-"
		s = s[1:]
	}
	eIdx := strings.IndexByte(s, 'e')
	mant := s[:eIdx]
	exp, _ := strconv.Atoi(s[eIdx+1:])
	digits := strings.Replace(mant, ".", "", 1)

	if exp < -4 || exp >= 16 {
		esign := "+"
		ea := exp
		if exp < 0 {
			esign = "-"
			ea = -exp
		}
		return fmt.Sprintf("%s%se%s%02d", neg, mant, esign, ea)
	}

	if exp >= 0 {
		if exp+1 >= len(digits) {
			intPart := digits + strings.Repeat("0", exp+1-len(digits))
			return neg + intPart + ".0"
		}
		return neg + digits[:exp+1] + "." + digits[exp+1:]
	}
	return neg + "0." + strings.Repeat("0", -exp-1) + digits
}

// ---------------------------------------------------------------------------
// Python-compat scalar helpers
// ---------------------------------------------------------------------------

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
		return pyFloatRepr(t)
	case json.Number:
		return string(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// asString returns v as a string when it already is one, else "".
func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// pyTypeName mirrors Python type(v).__name__ for YAML-loaded values.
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
	case map[string]any, *orderedObject:
		return "dict"
	default:
		return "object"
	}
}

// pyRepr mirrors Python repr(v) for the scalar types produced by a YAML load.
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + t + "'"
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
		return pyFloatRepr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyInt mirrors Python int(v): passthrough for ints, truncation for floats,
// 0/1 for bool, and base-10 parsing for strings. The second result is false when
// int(v) would raise (Python TypeError/ValueError).
func pyInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(t)
		s = strings.ReplaceAll(s, "_", "")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// pyBool mirrors Python bool(v) truthiness for YAML/JSON-loaded values.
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
	case []any:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	case *orderedObject:
		return len(t.keys) != 0
	default:
		return true
	}
}

// coerceInstallAllowed mirrors the install_allowed parsing: strings accept
// "true"/"yes"/"1" (case-insensitive, trimmed); everything else uses bool(v).
func coerceInstallAllowed(v any) bool {
	if s, ok := v.(string); ok {
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "true" || s == "yes" || s == "1"
	}
	return pyBool(v)
}

// isoformatUTC mirrors datetime.now(timezone.utc).isoformat(): a UTC timestamp
// with 6-digit microseconds (omitted only when zero) and a +00:00 offset.
func isoformatUTC(t time.Time) string {
	t = t.UTC()
	base := t.Format("2006-01-02T15:04:05")
	micro := t.Nanosecond() / 1000
	if micro != 0 {
		base += fmt.Sprintf(".%06d", micro)
	}
	return base + "+00:00"
}

// parseISOTime mirrors datetime.fromisoformat: it parses an ISO-8601 timestamp,
// assuming UTC when no offset is present (Python then applies .replace(tzinfo=utc)).
// The second result is false when parsing fails.
func parseISOTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	// Normalize a trailing 'Z' to +00:00 (Python 3.11+ accepts 'Z').
	if strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "z") {
		s = s[:len(s)-1] + "+00:00"
	}
	layouts := []string{
		"2006-01-02T15:04:05.999999999-07:00",
		"2006-01-02T15:04:05-07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	// Naive (offset-less) timestamps: assume UTC.
	naive := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, l := range naive {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
