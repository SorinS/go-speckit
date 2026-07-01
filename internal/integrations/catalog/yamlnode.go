// YAML helpers for reading and writing the integration catalog config file
// (.specify/integration-catalogs.yml).
//
// Python add_catalog / remove_catalog use yaml.safe_load + yaml.dump. The Go
// port mirrors the established workflows/catalog.go approach: validation is
// performed on a plain decoded value tree (so error messages can report Python
// type names / repr), while the on-disk rewrite manipulates a yaml.v3 node tree
// so existing entries pass through unchanged.
package intcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// sha256Hex16 returns the first 16 hex characters of the SHA-256 of s
// (Python hashlib.sha256(s.encode()).hexdigest()[:16]).
func sha256Hex16(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// yamlSafeLoad parses YAML the way Python's yaml.safe_load does for the purposes
// of this package: an empty/blank document yields nil, otherwise a Python-typed
// value tree (see yamlToAny). A parse error is returned to the caller.
func yamlSafeLoad(data []byte) (any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return nil, nil
	}
	return yamlToAny(&doc), nil
}

// ---------------------------------------------------------------------------
// Decoded value tree (Python-typed)
// ---------------------------------------------------------------------------

// yamlToAny converts a yaml.v3 node into a Python-safe_load-like value tree:
// mappings become *orderedObject (string keys), sequences []any, and scalars
// string/int64/float64/bool/nil. Order is preserved so priority/name defaulting
// and round-trips match Python's dict/list iteration.
func yamlToAny(n *yaml.Node) any {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return yamlToAny(n.Content[0])
	case yaml.MappingNode:
		o := newOrderedObject()
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := pyStr(yamlScalarToAny(n.Content[i]))
			o.Set(key, yamlToAny(n.Content[i+1]))
		}
		return o
	case yaml.SequenceNode:
		arr := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			arr = append(arr, yamlToAny(c))
		}
		return arr
	case yaml.ScalarNode:
		return yamlScalarToAny(n)
	case yaml.AliasNode:
		return yamlToAny(n.Alias)
	default:
		return nil
	}
}

// yamlScalarToAny resolves a scalar node to a Go value using the tag yaml.v3
// assigned. Quoted scalars are always strings.
func yamlScalarToAny(n *yaml.Node) any {
	if n == nil {
		return nil
	}
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
		return n.Value
	}
	switch n.Tag {
	case "!!null":
		return nil
	case "!!bool":
		return strings.EqualFold(n.Value, "true") || strings.EqualFold(n.Value, "yes") || strings.EqualFold(n.Value, "on")
	case "!!int":
		if iv, err := strconv.ParseInt(n.Value, 0, 64); err == nil {
			return iv
		}
		return n.Value
	case "!!float":
		if fv, err := strconv.ParseFloat(n.Value, 64); err == nil {
			return fv
		}
		return n.Value
	default:
		return n.Value
	}
}

// ---------------------------------------------------------------------------
// yaml.v3 node builders / accessors (order-preserving config rewrite)
// ---------------------------------------------------------------------------

func newMappingNode() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func scalarStr(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

func scalarInt(n int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(n)}
}

func scalarBool(b bool) *yaml.Node {
	v := "false"
	if b {
		v = "true"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: v}
}

func mappingGet(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func mappingSet(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content, scalarStr(key), val)
}

// newCatalogEntryNode builds the mapping node for a freshly appended catalog
// entry, matching the key order Python writes: name, url, priority,
// install_allowed, description.
func newCatalogEntryNode(name, urlStr string, priority int) *yaml.Node {
	n := newMappingNode()
	mappingSet(n, "name", scalarStr(name))
	mappingSet(n, "url", scalarStr(urlStr))
	mappingSet(n, "priority", scalarInt(priority))
	mappingSet(n, "install_allowed", scalarBool(true))
	mappingSet(n, "description", scalarStr(""))
	return n
}
