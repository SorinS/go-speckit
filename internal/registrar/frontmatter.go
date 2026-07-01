// Package registrar ports src/specify_cli/agents.py — the CommandRegistrar
// class and its module helpers. It provides the shared infrastructure for
// registering commands with AI agents: parsing/rendering command frontmatter,
// writing command files into agent-specific directories in the correct format
// (Markdown, TOML, YAML recipe, or SKILL.md), and the per-agent registrar
// configuration derived from the integration registry.
//
// This file ports the frontmatter data model plus parse_frontmatter and
// render_frontmatter. Python dicts preserve insertion/document order and
// yaml.dump(..., sort_keys=False) relies on it; a plain Go map would be emitted
// in sorted key order by yaml.v3 (see internal/util.DumpFrontmatter). To stay
// byte-faithful, parsed and synthesized frontmatter is modeled recursively with
// the order-preserving OrderedMap type; the public ParseFrontmatter still
// returns a map[string]any as mandated.
package registrar

import (
	"strings"

	"github.com/sorins/go-speckit/internal/util"
	"gopkg.in/yaml.v3"
)

// OrderedMap is an insertion-ordered string-keyed mapping. It stands in for the
// Python dict used throughout agents.py, whose order flows from
// yaml.safe_load through yaml.dump(sort_keys=False). Values may be scalars
// (string/int/float64/bool/nil), []any, or nested *OrderedMap.
type OrderedMap struct {
	keys []string
	vals map[string]any
}

// NewOrderedMap returns an empty OrderedMap.
func NewOrderedMap() *OrderedMap {
	return &OrderedMap{vals: map[string]any{}}
}

// Get returns the value stored under key and whether it was present.
func (m *OrderedMap) Get(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.vals[key]
	return v, ok
}

// GetOr returns the value stored under key, or def when absent.
func (m *OrderedMap) GetOr(key string, def any) any {
	if v, ok := m.Get(key); ok {
		return v
	}
	return def
}

// Has reports whether key is present.
func (m *OrderedMap) Has(key string) bool {
	_, ok := m.Get(key)
	return ok
}

// Set stores value under key, appending the key on first insertion and
// preserving position on update (matching Python dict assignment semantics).
func (m *OrderedMap) Set(key string, value any) {
	if m.vals == nil {
		m.vals = map[string]any{}
	}
	if _, ok := m.vals[key]; !ok {
		m.keys = append(m.keys, key)
	}
	m.vals[key] = value
}

// Delete removes key if present (matching dict.pop(key, None)).
func (m *OrderedMap) Delete(key string) {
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
func (m *OrderedMap) Keys() []string {
	if m == nil {
		return nil
	}
	return m.keys
}

// Len returns the number of entries.
func (m *OrderedMap) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// MarshalYAML emits the map as an ordered YAML mapping node so nested order is
// preserved on render.
func (m *OrderedMap) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, k := range m.keys {
		kn := &yaml.Node{}
		if err := kn.Encode(k); err != nil {
			return nil, err
		}
		vn := &yaml.Node{}
		if err := vn.Encode(m.vals[k]); err != nil {
			return nil, err
		}
		node.Content = append(node.Content, kn, vn)
	}
	return node, nil
}

// toMap recursively converts the ordered structure into plain Go containers
// (map[string]any / []any). Order is necessarily lost; used only by the public
// map-returning ParseFrontmatter.
func (m *OrderedMap) toMap() map[string]any {
	out := make(map[string]any, len(m.keys))
	for _, k := range m.keys {
		out[k] = plainValue(m.vals[k])
	}
	return out
}

func plainValue(v any) any {
	switch t := v.(type) {
	case *OrderedMap:
		return t.toMap()
	case []any:
		arr := make([]any, len(t))
		for i := range t {
			arr[i] = plainValue(t[i])
		}
		return arr
	default:
		return v
	}
}

// deepCopyValue clones an ordered frontmatter value, mirroring copy.deepcopy so
// mutations (path rewriting, key stripping) do not touch the source.
func deepCopyValue(v any) any {
	switch t := v.(type) {
	case *OrderedMap:
		nm := NewOrderedMap()
		for _, k := range t.keys {
			nm.Set(k, deepCopyValue(t.vals[k]))
		}
		return nm
	case []any:
		na := make([]any, len(t))
		for i := range t {
			na[i] = deepCopyValue(t[i])
		}
		return na
	default:
		return v
	}
}

// shallowCopyOM mirrors Python dict(frontmatter): a new mapping sharing value
// references, preserving order.
func shallowCopyOM(m *OrderedMap) *OrderedMap {
	nm := NewOrderedMap()
	if m == nil {
		return nm
	}
	for _, k := range m.keys {
		nm.Set(k, m.vals[k])
	}
	return nm
}

// nodeToValue converts a decoded YAML node into the ordered value model.
func nodeToValue(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return nodeToValue(n.Content[0])
	case yaml.MappingNode:
		om := NewOrderedMap()
		for i := 0; i+1 < len(n.Content); i += 2 {
			var key string
			_ = n.Content[i].Decode(&key)
			om.Set(key, nodeToValue(n.Content[i+1]))
		}
		return om
	case yaml.SequenceNode:
		arr := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			arr = append(arr, nodeToValue(c))
		}
		return arr
	case yaml.ScalarNode:
		var v any
		_ = n.Decode(&v)
		return v
	case yaml.AliasNode:
		if n.Alias != nil {
			return nodeToValue(n.Alias)
		}
		return nil
	}
	return nil
}

// parseFrontmatterNode is the order-preserving parser used by the register
// pipeline. It ports CommandRegistrar.parse_frontmatter, returning the
// frontmatter as an *OrderedMap (never nil) and the stripped body.
func parseFrontmatterNode(content string) (*OrderedMap, string) {
	if !strings.HasPrefix(content, "---") {
		return NewOrderedMap(), content
	}

	// Python: content.find("---", 3) — a naive (not line-anchored) search.
	rel := strings.Index(content[3:], "---")
	if rel == -1 {
		return NewOrderedMap(), content
	}
	end := rel + 3

	frontmatterStr := strings.TrimSpace(content[3:end])
	body := strings.TrimSpace(content[end+3:])

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(frontmatterStr), &doc); err != nil {
		return NewOrderedMap(), body
	}
	if om, ok := nodeToValue(&doc).(*OrderedMap); ok {
		return om, body
	}
	// safe_load returned None or a non-dict → treat as {}.
	return NewOrderedMap(), body
}

// ParseFrontmatter parses YAML frontmatter from Markdown content, returning the
// frontmatter as a plain map and the body. Ports
// CommandRegistrar.parse_frontmatter. Note: the returned map does not preserve
// key order (Go maps are unordered); the internal register pipeline uses the
// order-preserving parseFrontmatterNode instead.
func ParseFrontmatter(content string) (map[string]any, string) {
	om, body := parseFrontmatterNode(content)
	return om.toMap(), body
}

// RenderFrontmatter renders a frontmatter mapping as YAML with delimiters.
// Ports CommandRegistrar.render_frontmatter. It accepts an order-preserving
// *OrderedMap (used by the register pipeline) or a plain map[string]any (whose
// keys yaml.v3 emits in sorted order). An empty mapping renders as "".
func RenderFrontmatter(fm any) string {
	if isEmptyMapping(fm) {
		return ""
	}
	yamlStr := util.DumpFrontmatter(fm)
	return "---\n" + yamlStr + "\n---\n"
}

func isEmptyMapping(fm any) bool {
	switch t := fm.(type) {
	case nil:
		return true
	case *OrderedMap:
		return t.Len() == 0
	case map[string]any:
		return len(t) == 0
	default:
		return false
	}
}
