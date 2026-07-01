package intcatalog

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newCat(t *testing.T) (*IntegrationCatalog, string) {
	t.Helper()
	root := t.TempDir()
	return NewIntegrationCatalog(root), filepath.Join(root, ".specify", configFilename)
}

func TestAddCatalogParity(t *testing.T) {
	// fresh add
	c, p := newCat(t)
	if err := c.AddCatalog("https://a/c.json", ""); err != nil {
		t.Fatal(err)
	}
	entries, err := c.loadCatalogConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name != "catalog-1" || entries[0].URL != "https://a/c.json" ||
		entries[0].Priority != 1 || !entries[0].InstallAllowed {
		t.Fatalf("fresh add entries: %+v", entries)
	}

	// duplicate
	if err := c.AddCatalog("https://a/c.json", ""); err == nil ||
		err.Error() != "Catalog URL already configured: https://a/c.json" {
		t.Fatalf("dup err: %v", err)
	}

	// second add -> priority max+1, name catalog-2
	c2, p2 := newCat(t)
	if err := os.MkdirAll(filepath.Dir(p2), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p2, []byte("catalogs:\n- url: https://a/c.json\n  name: A\n  priority: 5\n"), 0o644)
	if err := c2.AddCatalog("https://b/c.json", ""); err != nil {
		t.Fatal(err)
	}
	e2, err := c2.loadCatalogConfig(p2)
	if err != nil {
		t.Fatal(err)
	}
	if len(e2) != 2 || e2[0].Name != "A" || e2[0].Priority != 5 ||
		e2[1].Name != "catalog-2" || e2[1].URL != "https://b/c.json" || e2[1].Priority != 6 {
		t.Fatalf("second add entries: %+v", e2)
	}

	// errors
	c3, _ := newCat(t)
	if err := c3.AddCatalog("   ", ""); err == nil || err.Error() != "Catalog URL must be non-empty." {
		t.Fatalf("empty url: %v", err)
	}
	if err := c3.AddCatalog("http://evil/c.json", ""); err == nil ||
		err.Error() != "Catalog URL must use HTTPS (got http://). HTTP is only allowed for localhost." {
		t.Fatalf("bad url: %v", err)
	}
	// bad url raises the base (non-validation) error type.
	badErr := c3.AddCatalog("http://evil/c.json", "")
	if _, ok := badErr.(*IntegrationCatalogError); !ok {
		t.Fatalf("bad url should be base IntegrationCatalogError, got %T", badErr)
	}

	c4, p4 := newCat(t)
	os.MkdirAll(filepath.Dir(p4), 0o755)
	os.WriteFile(p4, []byte("catalogs:\n- url: https://a/c.json\n  priority: xx\n"), 0o644)
	if err := c4.AddCatalog("https://b/c.json", ""); err == nil ||
		err.Error() != "Invalid catalog entry at index 0 in "+p4+": 'priority' must be an integer, got 'xx'." {
		t.Fatalf("entry badpri: %v", err)
	}
}

func TestRemoveCatalogParity(t *testing.T) {
	// no file
	c, _ := newCat(t)
	if _, err := c.RemoveCatalog(0); err == nil || err.Error() != "No catalog config file found." {
		t.Fatalf("no file: %v", err)
	}

	// remove last -> file deleted, returns name
	c2, p2 := newCat(t)
	os.MkdirAll(filepath.Dir(p2), 0o755)
	os.WriteFile(p2, []byte("catalogs:\n- url: https://a/c.json\n  name: A\n  priority: 1\n"), 0o644)
	name, err := c2.RemoveCatalog(0)
	if err != nil || name != "A" {
		t.Fatalf("rm last: name=%q err=%v", name, err)
	}
	if pathExists(p2) {
		t.Fatalf("rm last should delete file")
	}

	// remove index 0 (display order by priority): entry B has priority 1 -> display 0
	c3, p3 := newCat(t)
	os.MkdirAll(filepath.Dir(p3), 0o755)
	os.WriteFile(p3, []byte("catalogs:\n- url: https://a/c.json\n  name: A\n  priority: 2\n- url: https://b/c.json\n  name: B\n  priority: 1\n"), 0o644)
	name, err = c3.RemoveCatalog(0)
	if err != nil || name != "B" {
		t.Fatalf("rm two: name=%q err=%v", name, err)
	}
	rem, err := c3.loadCatalogConfig(p3)
	if err != nil || len(rem) != 1 || rem[0].Name != "A" {
		t.Fatalf("rm two remaining: %+v err=%v", rem, err)
	}

	// out of range
	c4, p4 := newCat(t)
	os.MkdirAll(filepath.Dir(p4), 0o755)
	os.WriteFile(p4, []byte("catalogs:\n- url: https://a/c.json\n  priority: 1\n"), 0o644)
	if _, err := c4.RemoveCatalog(5); err == nil || err.Error() != "Catalog index 5 out of range (0-0)." {
		t.Fatalf("oob: %v", err)
	}

	// empty list
	c5, p5 := newCat(t)
	os.MkdirAll(filepath.Dir(p5), 0o755)
	os.WriteFile(p5, []byte("catalogs: []\n"), 0o644)
	if _, err := c5.RemoveCatalog(0); err == nil || err.Error() != "Catalog config contains no catalog entries." {
		t.Fatalf("empty: %v", err)
	}
}

func descOf(t *testing.T, text string) (*IntegrationDescriptor, error) {
	t.Helper()
	d := t.TempDir()
	p := filepath.Join(d, "integration.yml")
	os.WriteFile(p, []byte(text), 0o644)
	return NewIntegrationDescriptor(p)
}

func TestDescriptorParity(t *testing.T) {
	cases := []struct{ name, text, wantErr string }{
		{"missing-top", "schema_version: '1.0'", "Missing required field: integration"},
		{"bad-schema", "schema_version: '2.0'\nintegration: {}\nrequires: {}\nprovides: {}", "Unsupported schema version: 2.0 (expected 1.0)"},
		{"bad-id", "schema_version: '1.0'\nintegration:\n  id: Bad_ID\n  name: N\n  version: '1.0.0'\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides:\n  scripts: [a.sh]", "Invalid integration ID 'Bad_ID': must be lowercase alphanumeric with hyphens only"},
		{"bad-ver", "schema_version: '1.0'\nintegration:\n  id: x\n  name: N\n  version: notaver\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides:\n  scripts: [a.sh]", "Invalid version 'notaver'"},
		{"no-cmd-no-script", "schema_version: '1.0'\nintegration:\n  id: x\n  name: N\n  version: '1.0'\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides: {}", "Integration must provide at least one command or script"},
		{"bad-script-abs", "schema_version: '1.0'\nintegration:\n  id: x\n  name: N\n  version: '1.0'\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides:\n  scripts: ['/etc/x']", "Script entry must be a relative path without '..': /etc/x"},
		{"bad-cmd-dotdot", "schema_version: '1.0'\nintegration:\n  id: x\n  name: N\n  version: '1.0'\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides:\n  commands:\n  - name: c\n    file: ../x.md", "Command entry 'file' must be a relative path without '..': ../x.md"},
		{"int-field", "schema_version: '1.0'\nintegration:\n  id: x\n  name: 5\n  version: '1.0'\n  description: D\nrequires:\n  speckit_version: '>=0.1'\nprovides:\n  scripts: [a.sh]", "integration.name must be a string, got int"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := descOf(t, tc.text)
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("got %v want %q", err, tc.wantErr)
			}
		})
	}

	okText := "schema_version: '1.0'\nintegration:\n  id: my-agent\n  name: My Agent\n  version: '1.2.3'\n  description: Desc\n  author: org\nrequires:\n  speckit_version: '>=0.6.0'\n  tools:\n  - name: t1\nprovides:\n  commands:\n  - name: cmd\n    file: cmd.md\n  scripts:\n  - s.sh"
	d, err := descOf(t, okText)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID() != "my-agent" || d.Name() != "My Agent" || d.Version() != "1.2.3" ||
		d.RequiresSpeckitVersion() != ">=0.6.0" {
		t.Fatalf("accessors: %q %q %q %q", d.ID(), d.Name(), d.Version(), d.RequiresSpeckitVersion())
	}
	if len(d.Commands()) != 1 || d.Commands()[0]["name"] != "cmd" || d.Commands()[0]["file"] != "cmd.md" {
		t.Fatalf("commands: %+v", d.Commands())
	}
	if len(d.Scripts()) != 1 || d.Scripts()[0] != "s.sh" {
		t.Fatalf("scripts: %+v", d.Scripts())
	}
	if len(d.Tools()) != 1 || d.Tools()[0]["name"] != "t1" {
		t.Fatalf("tools: %+v", d.Tools())
	}
	h, err := d.GetHash()
	if err != nil {
		t.Fatal(err)
	}
	if h != "sha256:39c3aea79df386619fc0fa057be69640cd6a694c874bdfce1a9b1e4ee9ba1ba7" {
		t.Fatalf("hash mismatch: %s", h)
	}
}

// fakeResp implements CatalogResponse over a byte body.
type fakeResp struct {
	r   io.Reader
	url string
}

func (f *fakeResp) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *fakeResp) Close() error               { return nil }
func (f *fakeResp) GetURL() string             { return f.url }

func TestSearchMergeParity(t *testing.T) {
	cat1 := `{"schema_version":"1.0","integrations":{"a":{"name":"Alpha","description":"first","tags":["cli","x"],"author":"Org"},"b":{"name":"Beta","tags":["web"],"author":"Other"}}}`
	cat2 := `{"schema_version":"1.0","integrations":{"a":{"name":"AlphaCommunity"},"c":{"name":"Gamma","tags":["cli"]}}}`

	old := OpenURL
	defer func() { OpenURL = old }()
	OpenURL = func(u string, timeout int) (CatalogResponse, error) {
		body := cat2
		if u == defaultCatalogURL {
			body = cat1
		}
		return &fakeResp{r: strings.NewReader(body), url: u}, nil
	}

	c := NewIntegrationCatalog(t.TempDir())
	ids := func(rows []map[string]any) []string {
		out := []string{}
		for _, r := range rows {
			out = append(out, r["id"].(string))
		}
		return out
	}

	all, err := c.Search("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(all), ","); got != "a,b,c" {
		t.Fatalf("merged ids: %s", got)
	}
	info, err := c.GetIntegrationInfo("a")
	if err != nil {
		t.Fatal(err)
	}
	if info["name"] != "Alpha" || info["_catalog_name"] != "default" || info["_install_allowed"] != true {
		t.Fatalf("a info: %+v", info)
	}
	cli, _ := c.Search("cli", "", "")
	if got := strings.Join(ids(cli), ","); got != "a,c" {
		t.Fatalf("search cli: %s", got)
	}
	web, _ := c.Search("", "web", "")
	if got := strings.Join(ids(web), ","); got != "b" {
		t.Fatalf("search tag web: %s", got)
	}
	org, _ := c.Search("", "", "org")
	if got := strings.Join(ids(org), ","); got != "a" {
		t.Fatalf("search author org: %s", got)
	}
	beta, _ := c.Search("beta", "", "")
	if got := strings.Join(ids(beta), ","); got != "b" {
		t.Fatalf("search q beta: %s", got)
	}
}
