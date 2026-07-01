// Ordered frontmatter parsing.
//
// The skill scaffolding and the {CORE_TEMPLATE} substitution need command
// frontmatter as an order-preserving registrar.OrderedMap (to feed
// ResolveSkillPlaceholders / ApplyArgumentHint and to re-dump byte-identically
// via util.DumpFrontmatter). The registrar's own order-preserving parser
// (parseFrontmatterNode) is unexported, so it is re-ported here against the same
// naive fence search (content.find("---", 3)) Python's parse_frontmatter uses.
package presets

import (
	"strings"

	"github.com/sorins/go-speckit/internal/registrar"
	"gopkg.in/yaml.v3"
)

// parseFrontmatterOM ports CommandRegistrar.parse_frontmatter, returning the
// frontmatter as an *registrar.OrderedMap (never nil) and the stripped body.
func parseFrontmatterOM(content string) (*registrar.OrderedMap, string) {
	if !strings.HasPrefix(content, "---") {
		return registrar.NewOrderedMap(), content
	}
	rel := strings.Index(content[3:], "---")
	if rel == -1 {
		return registrar.NewOrderedMap(), content
	}
	end := rel + 3
	frontmatterStr := strings.TrimSpace(content[3:end])
	body := strings.TrimSpace(content[end+3:])

	om := parseYAMLToOM(frontmatterStr)
	if om == nil {
		return registrar.NewOrderedMap(), body
	}
	return om, body
}

// parseYAMLToOM decodes YAML text into a registrar.OrderedMap (with nested
// *registrar.OrderedMap for mappings). It returns an empty OrderedMap when the
// document is not a mapping (safe_load returned None or a non-dict → treat as
// {}), matching parse_frontmatter's behavior.
func parseYAMLToOM(text string) *registrar.OrderedMap {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return registrar.NewOrderedMap()
	}
	if om, ok := nodeToOMValue(&doc).(*registrar.OrderedMap); ok {
		return om
	}
	return registrar.NewOrderedMap()
}

// nodeToOMValue converts a decoded YAML node into the ordered value model
// (mirrors registrar.nodeToValue).
func nodeToOMValue(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return nodeToOMValue(n.Content[0])
	case yaml.MappingNode:
		om := registrar.NewOrderedMap()
		for i := 0; i+1 < len(n.Content); i += 2 {
			var key string
			_ = n.Content[i].Decode(&key)
			om.Set(key, nodeToOMValue(n.Content[i+1]))
		}
		return om
	case yaml.SequenceNode:
		arr := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			arr = append(arr, nodeToOMValue(c))
		}
		return arr
	case yaml.ScalarNode:
		var v any
		_ = n.Decode(&v)
		return v
	case yaml.AliasNode:
		if n.Alias != nil {
			return nodeToOMValue(n.Alias)
		}
		return nil
	}
	return nil
}

// omHasKey reports whether an OrderedMap contains key with a non-absent value.
func omHasKey(m *registrar.OrderedMap, key string) bool { return m.Has(key) }
