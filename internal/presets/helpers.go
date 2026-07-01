package presets

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sort"

	"gopkg.in/yaml.v3"
)

// yamlSafeLoad mirrors yaml.safe_load: it decodes a YAML document into
// map[string]any / []any / scalars, returning nil for an empty document.
func yamlSafeLoad(raw []byte) (any, error) {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, nil
	}
	return normalizeYAML(doc), nil
}

// getMapOr mirrors Python dict.get(key, default): a present key (even with a
// nil value) returns its value; an absent key returns def.
func getMapOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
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
	default:
		return pyStrScalar(v)
	}
}

// stableSortByPriority sorts catalog entries by ascending priority (stable,
// matching Python list.sort).
func stableSortByPriority(entries []PresetCatalogEntry) {
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
}

// sha256Hex returns the hex-encoded SHA-256 of s.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// readAllClose reads a response body to completion and closes it.
func readAllClose(r interface {
	io.Reader
	Close() error
}) ([]byte, error) {
	defer r.Close()
	return io.ReadAll(r)
}
