package intcatalog

import (
	"errors"
	"strings"
	"testing"
)

func TestFetchCacheAndFailure(t *testing.T) {
	old := OpenURL
	defer func() { OpenURL = old }()

	// All catalogs fail -> aggregate error.
	OpenURL = func(u string, timeout int) (CatalogResponse, error) {
		return nil, errors.New("boom")
	}
	c := NewIntegrationCatalog(t.TempDir())
	_, err := c.Search("", "", "")
	if err == nil || err.Error() != "Failed to fetch any integration catalog" {
		t.Fatalf("all-fail err: %v", err)
	}

	// Cache reuse: second Search must not re-hit OpenURL.
	cat := `{"schema_version":"1.0","integrations":{"a":{"name":"A"}}}`
	calls := 0
	OpenURL = func(u string, timeout int) (CatalogResponse, error) {
		calls++
		return &fakeResp{r: strings.NewReader(cat), url: u}, nil
	}
	c2 := NewIntegrationCatalog(t.TempDir())
	if _, err := c2.Search("", "", ""); err != nil {
		t.Fatal(err)
	}
	first := calls
	if _, err := c2.Search("", "", ""); err != nil {
		t.Fatal(err)
	}
	if calls != first {
		t.Fatalf("expected cache reuse, calls went %d -> %d", first, calls)
	}
	// ClearCache forces refetch.
	c2.ClearCache()
	if _, err := c2.Search("", "", ""); err != nil {
		t.Fatal(err)
	}
	if calls == first {
		t.Fatalf("expected refetch after ClearCache")
	}
}

func TestGetActiveCatalogsDefaultAndEnv(t *testing.T) {
	c := NewIntegrationCatalog(t.TempDir())
	t.Setenv("SPECKIT_INTEGRATION_CATALOG_URL", "")
	def, err := c.GetActiveCatalogs()
	if err != nil {
		t.Fatal(err)
	}
	if len(def) != 2 || def[0].Name != "default" || def[0].Priority != 1 || !def[0].InstallAllowed ||
		def[1].Name != "community" || def[1].Priority != 2 || def[1].InstallAllowed {
		t.Fatalf("default catalogs: %+v", def)
	}

	t.Setenv("SPECKIT_INTEGRATION_CATALOG_URL", "https://custom/c.json")
	env, err := c.GetActiveCatalogs()
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 1 || env[0].Name != "custom" || env[0].URL != "https://custom/c.json" ||
		env[0].Priority != 1 || !env[0].InstallAllowed ||
		env[0].Description != "Custom catalog via SPECKIT_INTEGRATION_CATALOG_URL" {
		t.Fatalf("env catalog: %+v", env)
	}
}
