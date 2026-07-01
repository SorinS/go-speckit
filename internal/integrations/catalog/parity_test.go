package intcatalog

import (
	"os"
	"path/filepath"
	"testing"
)

func writeCfg(t *testing.T, text string) *IntegrationCatalog {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, ".specify", configFilename)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return NewIntegrationCatalog(root)
}

func loadErr(t *testing.T, text string) string {
	t.Helper()
	c := writeCfg(t, text)
	p := filepath.Join(c.ProjectRoot, ".specify", configFilename)
	_, err := c.loadCatalogConfig(p)
	if err == nil {
		return "OK"
	}
	// Normalize the config path to CFG for comparison with Python ground truth.
	return replaceAll(err.Error(), p, "CFG")
}

func replaceAll(s, old, new string) string {
	out := ""
	for {
		i := indexOf(s, old)
		if i < 0 {
			return out + s
		}
		out += s[:i] + new
		s = s[i+len(old):]
	}
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestLoadCatalogConfigParity(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"empty", "catalogs: []", "Catalog config CFG exists but contains no 'catalogs' entries. Remove the file to use built-in defaults, or add valid catalog entries."},
		{"nokey", "other: 1", "Catalog config CFG exists but contains no 'catalogs' entries. Remove the file to use built-in defaults, or add valid catalog entries."},
		{"notlist", "catalogs: 5", "Invalid catalog config CFG: 'catalogs' must be a list, got int"},
		{"nullcatalogs", "catalogs:", "Invalid catalog config CFG: 'catalogs' must be a list, got NoneType"},
		{"entrynotmap", "catalogs:\n- 5", "Invalid catalog config CFG: catalog entry at index 0: expected a mapping, got int"},
		{"badurl", "catalogs:\n- url: http://evil.com/c.json", "Invalid catalog URL in CFG at index 0: Catalog URL must use HTTPS (got http://). HTTP is only allowed for localhost."},
		{"badpri", "catalogs:\n- url: https://a/c.json\n  priority: abc", "Invalid catalog config CFG: Invalid priority for catalog '1': expected integer, got 'abc'"},
		{"boolpri", "catalogs:\n- url: https://a/c.json\n  priority: true", "Invalid catalog config CFG: Invalid priority for catalog '1': expected integer, got True"},
		{"skipped", "catalogs:\n- name: x\n- url: ''", "Catalog config CFG contains 2 entries but none have valid URLs (entries at indices [0, 1] were skipped). Each catalog entry must have a 'url' field."},
		{"rootnotmap", "- 1\n- 2", "Invalid catalog config CFG: expected a YAML mapping at the root"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := loadErr(t, tc.text)
			if got != tc.want {
				t.Errorf("mismatch\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestLoadCatalogConfigOK(t *testing.T) {
	c := writeCfg(t, "catalogs:\n- url: https://a/c.json\n  name: A\n  priority: 2\n  install_allowed: yes\n- url: https://b/c.json\n  priority: 1")
	p := filepath.Join(c.ProjectRoot, ".specify", configFilename)
	entries, err := c.loadCatalogConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []IntegrationCatalogEntry{
		{URL: "https://b/c.json", Name: "catalog-2", Priority: 1, InstallAllowed: false, Description: ""},
		{URL: "https://a/c.json", Name: "A", Priority: 2, InstallAllowed: true, Description: ""},
	}
	if len(entries) != len(want) {
		t.Fatalf("len %d != %d", len(entries), len(want))
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry %d: got %+v want %+v", i, entries[i], want[i])
		}
	}
}

func TestCacheEmitByteFaithful(t *testing.T) {
	// Byte-exact match to Python json.dumps(indent=2).
	v, err := decodeOrdered([]byte(`{"schema_version":"1.0","integrations":{"a":{"name":"A","tags":["x"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"schema_version\": \"1.0\",\n  \"integrations\": {\n    \"a\": {\n      \"name\": \"A\",\n      \"tags\": [\n        \"x\"\n      ]\n    }\n  }\n}"
	if got := string(pyDump(v, 2)); got != want {
		t.Errorf("cache dump mismatch\n got: %q\nwant: %q", got, want)
	}
	meta := newOrderedObject()
	meta.Set("cached_at", "2026-06-30T12:00:00+00:00")
	meta.Set("catalog_url", "https://x/c.json")
	wantMeta := "{\n  \"cached_at\": \"2026-06-30T12:00:00+00:00\",\n  \"catalog_url\": \"https://x/c.json\"\n}"
	if got := string(pyDump(meta, 2)); got != wantMeta {
		t.Errorf("meta dump mismatch\n got: %q\nwant: %q", got, wantMeta)
	}
}
