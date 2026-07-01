// Ports src/specify_cli/bundler/lib/yamlio.py — YAML/JSON read-write helpers
// with path confinement.
//
// All reads/writes funnel through these functions so IO failures degrade into
// actionable *BundlerError values, and every path can be confined to an allowed
// root via EnsureWithin.
//
// Byte-format notes (documented for faithfulness):
//   - DumpJSON reproduces Python json.dump(indent=2, sort_keys=False) + a
//     trailing newline: 2-space indent, ": "/"," separators, ensure_ascii
//     (\uXXXX) escaping, no HTML (<>&) escaping, and preserved object key order.
//   - LoadJSON / LoadsJSON / LoadYAML decode objects/mappings into
//     *registrar.OrderedMap so key order round-trips like a Python dict; arrays
//     become []any, scalars stay as Go scalars.
//   - DumpYAML uses gopkg.in/yaml.v3 with 2-space indentation and OrderedMap to
//     honor sort_keys=False. Two residual differences from PyYAML remain (as
//     documented repo-wide): yaml.v3 indents block-sequence items under their
//     parent key whereas PyYAML aligns them to the key, and yaml.v3 quotes
//     scalars with double quotes / no allow_unicode escaping where PyYAML uses
//     single quotes. Callers needing byte-exact YAML must pass order-preserving
//     maps (*registrar.OrderedMap); a plain Go map is emitted in sorted-key
//     order.
//   - LoadYAML resolves scalars with yaml.v3's YAML 1.2 core schema; PyYAML uses
//     YAML 1.1 (e.g. yes/no/on/off booleans), a residual for exotic inputs.
package bundlerlib

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/registrar"
	"gopkg.in/yaml.v3"
)

// EnsureWithin ports ensure_within: resolve candidate and guarantee it stays
// within root, refusing path-traversal payloads and symlink escapes. Returns the
// resolved, confined path.
func EnsureWithin(root, candidate string) (string, error) {
	rootResolved := resolvePath(root)
	candidateResolved := resolvePath(candidate)
	if _, ok := lexicalRel(candidateResolved, rootResolved); !ok {
		return "", newBundlerError(fmt.Sprintf(
			"Refusing path '%s' — it escapes the allowed root '%s'.", candidate, root))
	}
	return candidateResolved, nil
}

// LoadYAML ports load_yaml: parse a YAML file, returning an empty mapping for an
// empty document.
func LoadYAML(path string) (any, error) {
	if !exists(path) {
		return nil, newBundlerError(fmt.Sprintf("File not found: %s", path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, newBundlerError(fmt.Sprintf("Could not read %s: %s", path, err))
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return nil, newBundlerError(fmt.Sprintf("Invalid YAML in %s: %s", path, err))
	}
	value, err := nodeToValue(&node)
	if err != nil {
		return nil, newBundlerError(fmt.Sprintf("Invalid YAML in %s: %s", path, err))
	}
	// Mirror `yaml.safe_load(handle) or {}`: a falsy result (None, empty, 0,
	// False, "") collapses to an empty mapping.
	if !pyTruthy(value) {
		return registrar.NewOrderedMap(), nil
	}
	return value, nil
}

// DumpYAML ports dump_yaml: write data as YAML to path (optionally confined to
// within; pass "" for no confinement). Returns the written path.
func DumpYAML(path string, data any, within string) (string, error) {
	if within != "" {
		confined, err := EnsureWithin(within, path)
		if err != nil {
			return "", err
		}
		path = confined
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(toYAMLValue(data)); err != nil {
		_ = enc.Close()
		return "", newBundlerError(fmt.Sprintf("Could not write %s: %s", path, err))
	}
	_ = enc.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return "", newBundlerError(fmt.Sprintf("Could not write %s: %s", path, err))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o666); err != nil {
		return "", newBundlerError(fmt.Sprintf("Could not write %s: %s", path, err))
	}
	return path, nil
}

// LoadJSON ports load_json: parse a JSON file.
func LoadJSON(path string) (any, error) {
	if !exists(path) {
		return nil, newBundlerError(fmt.Sprintf("File not found: %s", path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, newBundlerError(fmt.Sprintf("Could not read %s: %s", path, err))
	}
	value, err := decodeJSONOrdered(data)
	if err != nil {
		return nil, newBundlerError(fmt.Sprintf("Invalid JSON in %s: %s", path, err))
	}
	return value, nil
}

// LoadsJSON ports loads_json: parse JSON from a string.
func LoadsJSON(text, origin string) (any, error) {
	if origin == "" {
		origin = "<string>"
	}
	value, err := decodeJSONOrdered([]byte(text))
	if err != nil {
		return nil, newBundlerError(fmt.Sprintf("Invalid JSON from %s: %s", origin, err))
	}
	return value, nil
}

// DumpJSON ports dump_json: write data as pretty JSON to path (optionally
// confined to within; pass "" for no confinement). Returns the written path.
func DumpJSON(path string, data any, within string) (string, error) {
	if within != "" {
		confined, err := EnsureWithin(within, path)
		if err != nil {
			return "", err
		}
		path = confined
	}
	content := encodeJSONPython(data) + "\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return "", newBundlerError(fmt.Sprintf("Could not write %s: %s", path, err))
	}
	if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
		return "", newBundlerError(fmt.Sprintf("Could not write %s: %s", path, err))
	}
	return path, nil
}

var windowsDriveRE = regexp.MustCompile(`^[A-Za-z]:`)

// IsSafeRelpath ports is_safe_relpath: true if rel is a project-relative path
// with no traversal/absolute parts. Platform-independent.
func IsSafeRelpath(rel string) bool {
	if rel == "" {
		return false
	}
	normalized := strings.ReplaceAll(rel, "\\", "/")
	if filepath.IsAbs(rel) || strings.HasPrefix(normalized, "/") {
		return false
	}
	if windowsDriveRE.MatchString(normalized) {
		return false
	}
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// YAML node → ordered value tree
// ---------------------------------------------------------------------------

func nodeToValue(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return nodeToValue(n.Content[0])
	case yaml.MappingNode:
		om := registrar.NewOrderedMap()
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, err := scalarKey(n.Content[i])
			if err != nil {
				return nil, err
			}
			val, err := nodeToValue(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			om.Set(key, val)
		}
		return om, nil
	case yaml.SequenceNode:
		arr := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			val, err := nodeToValue(c)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		return arr, nil
	case yaml.AliasNode:
		return nodeToValue(n.Alias)
	case yaml.ScalarNode:
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, nil
}

// scalarKey decodes a mapping-key node into its string form (mapping keys in the
// bundler config are always strings; non-string keys fall back to their Go
// string rendering).
func scalarKey(n *yaml.Node) (string, error) {
	var v any
	if err := n.Decode(&v); err != nil {
		return "", err
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	return fmt.Sprintf("%v", v), nil
}

// ---------------------------------------------------------------------------
// DumpYAML value normalization
// ---------------------------------------------------------------------------

// toYAMLValue converts a plain Go value into a form the encoder emits with
// deterministic key order: *registrar.OrderedMap keeps its insertion order,
// map[string]any becomes an OrderedMap with alphabetically-sorted keys (there
// is no order to preserve), lists convert element-wise, and scalars pass
// through.
func toYAMLValue(v any) any {
	switch t := v.(type) {
	case *registrar.OrderedMap:
		om := registrar.NewOrderedMap()
		for _, k := range t.Keys() {
			val, _ := t.Get(k)
			om.Set(k, toYAMLValue(val))
		}
		return om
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
		om := registrar.NewOrderedMap()
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, fmt.Sprintf("%v", k))
		}
		sort.Strings(keys)
		for _, k := range keys {
			om.Set(k, toYAMLValue(t[k]))
		}
		return om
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

// ---------------------------------------------------------------------------
// JSON decode (order-preserving) — ports json.load / json.loads
// ---------------------------------------------------------------------------

func decodeJSONOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}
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
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			obj := registrar.NewOrderedMap()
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

// ---------------------------------------------------------------------------
// JSON encode — ports json.dump(indent=2, sort_keys=False, ensure_ascii=True)
// ---------------------------------------------------------------------------

func encodeJSONPython(v any) string {
	var b strings.Builder
	encodeJSONValue(&b, v, 0)
	return b.String()
}

func encodeJSONValue(b *strings.Builder, v any, indent int) {
	switch t := v.(type) {
	case *registrar.OrderedMap:
		keys := t.Keys()
		vals := make([]any, len(keys))
		for i, k := range keys {
			vals[i], _ = t.Get(k)
		}
		encodeJSONObject(b, keys, vals, indent)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vals := make([]any, len(keys))
		for i, k := range keys {
			vals[i] = t[k]
		}
		encodeJSONObject(b, keys, vals, indent)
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
		b.WriteString(encodeJSONString(fmt.Sprintf("%v", t)))
	}
}

func encodeJSONObject(b *strings.Builder, keys []string, vals []any, indent int) {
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
		encodeJSONValue(b, vals[i], indent+1)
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
// default ensure_ascii=True: short escapes for common control chars, \u00xx for
// other control chars, \uXXXX (with surrogate pairs) for non-ASCII, and no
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

// ---------------------------------------------------------------------------
// path + truthiness helpers
// ---------------------------------------------------------------------------

// resolvePath mimics pathlib.Path.resolve(strict=False): make absolute, resolve
// symlinks for the longest existing prefix, leaving non-existent trailing
// components lexically normalized.
func resolvePath(p string) string {
	if !filepath.IsAbs(p) {
		if wd, err := os.Getwd(); err == nil {
			p = wd + string(os.PathSeparator) + p
		} else {
			p = filepath.Clean(p)
		}
	}
	var rem []string
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			full := resolved
			for i := len(rem) - 1; i >= 0; i-- {
				full = filepath.Join(full, rem[i])
			}
			return full
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		rem = append(rem, filepath.Base(cur))
		cur = parent
	}
}

// lexicalRel returns path relative to root using purely lexical rules
// (PurePath.relative_to). ok is false when path is not contained within root.
func lexicalRel(path, root string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// pyTruthy reports whether v is truthy in Python's sense (used by LoadYAML's
// `... or {}` and by active_integration's `a or b or c`).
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
	case int64:
		return t != 0
	case float64:
		return t != 0
	case json.Number:
		if n, err := t.Float64(); err == nil {
			return n != 0
		}
		return t.String() != ""
	case []any:
		return len(t) > 0
	case *registrar.OrderedMap:
		return t.Len() > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}
