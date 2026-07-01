// Package pyyaml provides a faithful, self-contained port of PyYAML's block-style
// emitter, matching yaml.safe_dump(value, default_flow_style=False,
// sort_keys=False, allow_unicode=True).
//
// yaml.v3 diverges from PyYAML on block-sequence indentation (it indents
// sequence items under their parent key; PyYAML does not), empty-string quoting,
// and a few scalar-style choices. This package reproduces PyYAML's emitter state
// machine (increase_indent / write_indent / write_indicator, the scalar
// analyzer, and the plain / single-quoted / double-quoted writers) so callers
// can produce byte-for-byte identical output.
//
// Callers control key order via the ordered Map type (Set/Get preserve insertion
// order); keys are never sorted. Plain Go maps are accepted too, but — because
// PyYAML with sort_keys=False emits dict order and Go maps have none — their keys
// are emitted in sorted order as a deterministic fallback.
package pyyaml

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Map is an insertion-ordered, string-keyed mapping. It stands in for a Python
// dict emitted via yaml.dump(sort_keys=False): keys are emitted in the order
// they were first Set. Values may be scalars (string/bool/nil/int/int64/float64),
// []any, *Map, or map[string]any.
type Map struct {
	keys []string
	vals map[string]any
}

// NewMap returns an empty ordered Map.
func NewMap() *Map {
	return &Map{vals: map[string]any{}}
}

// Get returns the value stored under key and whether it was present.
func (m *Map) Get(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.vals[key]
	return v, ok
}

// GetOr returns the value stored under key, or def when absent.
func (m *Map) GetOr(key string, def any) any {
	if v, ok := m.Get(key); ok {
		return v
	}
	return def
}

// Has reports whether key is present.
func (m *Map) Has(key string) bool {
	_, ok := m.Get(key)
	return ok
}

// Set stores value under key, appending the key on first insertion and
// preserving position on update (Python dict assignment semantics).
func (m *Map) Set(key string, value any) {
	if m.vals == nil {
		m.vals = map[string]any{}
	}
	if _, ok := m.vals[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.vals[key] = value
}

// Delete removes key if present (dict.pop(key, None) semantics).
func (m *Map) Delete(key string) {
	if m == nil {
		return
	}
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

// Keys returns the keys in insertion order.
func (m *Map) Keys() []string {
	if m == nil {
		return nil
	}
	return m.keys
}

// Len returns the number of entries.
func (m *Map) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// SafeDump serializes value the way PyYAML's yaml.safe_dump(value,
// default_flow_style=False, sort_keys=False, allow_unicode=True) does, returning
// the encoded document (with PyYAML's trailing newline and no "---" marker).
func SafeDump(value any) (string, error) {
	e := &emitter{
		bestWidth:    80,
		bestIndent:   2,
		allowUnicode: true,
		indent:       -1, // None
		column:       0,
		whitespace:   true,
		indention:    true,
	}
	e.emitNode(value, -1, false)
	// Document end: write_indent with self.indent == None (-> 0) emits the
	// single trailing newline.
	e.indent = 0
	e.writeIndent()
	return e.b.String(), nil
}

// emitter is a minimal port of yaml.emitter.Emitter's state for block emission.
type emitter struct {
	b            strings.Builder
	column       int
	whitespace   bool
	indention    bool
	bestWidth    int
	bestIndent   int
	indent       int // -1 represents PyYAML's None
	allowUnicode bool
}

// increaseIndentBlock ports increase_indent(flow=False, indentless).
func increaseIndentBlock(cur int, indentless bool) int {
	if cur < 0 {
		return 0
	}
	if indentless {
		return cur
	}
	return cur + 2
}

// increaseIndentFlow ports increase_indent(flow=True) (used around scalars).
func increaseIndentFlow(cur int) int {
	if cur < 0 {
		return 2
	}
	return cur + 2
}

// emitNode dispatches on value kind. curIndent is self.indent inherited from the
// enclosing container (-1 == None); inMapping is PyYAML's mapping_context.
func (e *emitter) emitNode(value any, curIndent int, inMapping bool) {
	switch v := value.(type) {
	case *Map:
		e.emitMapping(mapEntries(v), curIndent)
	case map[string]any:
		e.emitMapping(sortedEntries(v), curIndent)
	case []any:
		e.emitSequence(v, curIndent, inMapping)
	default:
		e.emitScalar(value, curIndent)
	}
}

type kv struct {
	k string
	v any
}

func mapEntries(m *Map) []kv {
	out := make([]kv, 0, m.Len())
	for _, k := range m.Keys() {
		v, _ := m.Get(k)
		out = append(out, kv{k, v})
	}
	return out
}

func sortedEntries(m map[string]any) []kv {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]kv, 0, len(keys))
	for _, k := range keys {
		out = append(out, kv{k, m[k]})
	}
	return out
}

// emitMapping ports expect_block_mapping (or the empty-mapping flow shortcut).
func (e *emitter) emitMapping(entries []kv, curIndent int) {
	if len(entries) == 0 {
		// check_empty_mapping -> flow "{}".
		e.writeIndicator("{", true, true, false)
		e.writeIndicator("}", false, false, false)
		return
	}
	newIndent := increaseIndentBlock(curIndent, false)
	for _, e2 := range entries {
		e.indent = newIndent
		e.writeIndent()
		// Key scalar (a simple key on the same line).
		e.emitScalar(e2.k, newIndent)
		// ':' value indicator, need_whitespace=False.
		e.writeIndicator(":", false, false, false)
		e.emitNode(e2.v, newIndent, true)
	}
}

// emitSequence ports expect_block_sequence (or the empty-sequence flow shortcut).
func (e *emitter) emitSequence(items []any, curIndent int, inMapping bool) {
	if len(items) == 0 {
		// check_empty_sequence -> flow "[]".
		e.writeIndicator("[", true, true, false)
		e.writeIndicator("]", false, false, false)
		return
	}
	indentless := inMapping && !e.indention
	newIndent := increaseIndentBlock(curIndent, indentless)
	for _, item := range items {
		e.indent = newIndent
		e.writeIndent()
		e.writeIndicator("-", true, false, true)
		e.emitNode(item, newIndent, false)
	}
}

// emitScalar ports expect_scalar + process_scalar for the safe_dump case.
func (e *emitter) emitScalar(value any, curIndent int) {
	text, style := scalarRepr(value, e.allowUnicode)
	// expect_scalar: increase_indent(flow=True) around process_scalar.
	e.indent = increaseIndentFlow(curIndent)
	switch style {
	case styleSingle:
		e.writeSingleQuoted(text)
	case styleDouble:
		e.writeDoubleQuoted(text)
	default:
		e.writePlain(text)
	}
}

// scalarRepr returns the emitted text and chosen style for a scalar value,
// mirroring PyYAML's SafeRepresenter + choose_scalar_style. Non-string scalars
// (bool/None/int/float) carry an explicit tag, so they always emit plain.
func scalarRepr(value any, allowUnicode bool) (string, int) {
	switch v := value.(type) {
	case nil:
		return "null", stylePlain
	case bool:
		if v {
			return "true", stylePlain
		}
		return "false", stylePlain
	case int:
		return strconv.Itoa(v), stylePlain
	case int64:
		return strconv.FormatInt(v, 10), stylePlain
	case float64:
		return reprFloat(v), stylePlain
	case string:
		return v, chooseScalarStyle(v, allowUnicode)
	default:
		// Fallback: treat as a string form.
		s := stringify(v)
		return s, chooseScalarStyle(s, allowUnicode)
	}
}

func stringify(v any) string {
	return fmt.Sprintf("%v", v)
}

// reprFloat mirrors PyYAML represent_float's repr(data) for finite values.
func reprFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	// PyYAML emits inf/nan as .inf/.nan; keep finite path faithful.
	if strings.ContainsAny(s, ".eEnN") {
		return s
	}
	return s + ".0"
}
