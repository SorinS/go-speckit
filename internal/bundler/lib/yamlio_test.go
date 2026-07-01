package bundlerlib

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sorins/go-speckit/internal/registrar"
)

func catalogPayload() *registrar.OrderedMap {
	entry := registrar.NewOrderedMap()
	entry.Set("id", "team-a")
	entry.Set("url", "https://x/c.json")
	entry.Set("priority", 0)
	entry.Set("install_policy", "prompt")
	root := registrar.NewOrderedMap()
	root.Set("schema_version", "1.0")
	root.Set("catalogs", []any{entry})
	return root
}

func TestDumpJSONByteExact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "records.json")
	if _, err := DumpJSON(path, catalogPayload(), dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := `{
  "schema_version": "1.0",
  "catalogs": [
    {
      "id": "team-a",
      "url": "https://x/c.json",
      "priority": 0,
      "install_policy": "prompt"
    }
  ]
}
`
	if string(got) != want {
		t.Errorf("DumpJSON mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestJSONRoundTripOrder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r.json")
	DumpJSON(path, catalogPayload(), dir)
	v, err := LoadJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	om, ok := v.(*registrar.OrderedMap)
	if !ok {
		t.Fatalf("LoadJSON returned %T", v)
	}
	if keys := om.Keys(); len(keys) != 2 || keys[0] != "schema_version" || keys[1] != "catalogs" {
		t.Errorf("key order not preserved: %v", om.Keys())
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yml")
	if _, err := DumpYAML(path, catalogPayload(), dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	t.Logf("DumpYAML output (residual: seq-indent + double-quote vs PyYAML):\n%s", got)
	v, err := LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	om := v.(*registrar.OrderedMap)
	if keys := om.Keys(); keys[0] != "schema_version" || keys[1] != "catalogs" {
		t.Errorf("YAML key order not preserved: %v", keys)
	}
	sv, _ := om.Get("schema_version")
	if sv != "1.0" {
		t.Errorf("schema_version=%v", sv)
	}
}

func TestLoadYAMLEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.yml")
	os.WriteFile(path, []byte(""), 0o644)
	v, err := LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	om, ok := v.(*registrar.OrderedMap)
	if !ok || om.Len() != 0 {
		t.Errorf("empty doc should be empty OrderedMap, got %T %v", v, v)
	}
}

func TestLoadYAMLMissing(t *testing.T) {
	_, err := LoadYAML(filepath.Join(t.TempDir(), "nope.yml"))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureWithin(t *testing.T) {
	dir := t.TempDir()
	inside := filepath.Join(dir, "a", "b.json")
	if _, err := EnsureWithin(dir, inside); err != nil {
		t.Errorf("inside should be ok: %v", err)
	}
	outside := filepath.Join(dir, "..", "evil.json")
	if _, err := EnsureWithin(dir, outside); err == nil {
		t.Error("outside should error")
	}
}

func TestIsSafeRelpath(t *testing.T) {
	cases := map[string]bool{
		"a/b.json": true, "": false, "/abs": false, "../x": false,
		"a/../b": false, "C:/x": false, `C:\x`: false, "a\\..\\b": false,
	}
	for in, want := range cases {
		if IsSafeRelpath(in) != want {
			t.Errorf("IsSafeRelpath(%q)=%v want %v", in, IsSafeRelpath(in), want)
		}
	}
}
