package manifest

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSerializeBytes(t *testing.T) {
	mf := New("copilot", t.TempDir(), "1.0", false)
	mf.installedAt = "2026-06-30T12:00:00.000000+00:00"
	mf.files.set("a.txt", "h1")
	mf.files.set("b.txt", "h2")

	want := "{\n" +
		"  \"integration\": \"copilot\",\n" +
		"  \"version\": \"1.0\",\n" +
		"  \"installed_at\": \"2026-06-30T12:00:00.000000+00:00\",\n" +
		"  \"files\": {\n" +
		"    \"a.txt\": \"h1\",\n" +
		"    \"b.txt\": \"h2\"\n" +
		"  }\n" +
		"}\n"
	if got := string(mf.serialize()); got != want {
		t.Fatalf("serialize mismatch:\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestSerializeEmptyFilesAndRecovered(t *testing.T) {
	mf := New("copilot", t.TempDir(), "1.0", false)
	mf.installedAt = "T"
	want := "{\n  \"integration\": \"copilot\",\n  \"version\": \"1.0\",\n  \"installed_at\": \"T\",\n  \"files\": {}\n}\n"
	if got := string(mf.serialize()); got != want {
		t.Fatalf("empty serialize mismatch:\n%q", got)
	}

	mf.files.set("a.txt", "h1")
	mf.recovered["a.txt"] = struct{}{}
	want2 := "{\n  \"integration\": \"copilot\",\n  \"version\": \"1.0\",\n  \"installed_at\": \"T\",\n" +
		"  \"files\": {\n    \"a.txt\": \"h1\"\n  },\n" +
		"  \"recovered_files\": [\n    \"a.txt\"\n  ]\n}\n"
	if got := string(mf.serialize()); got != want2 {
		t.Fatalf("recovered serialize mismatch:\n%q", got)
	}
}

func TestRecordSaveLoadRoundTrip(t *testing.T) {
	root := t.TempDir()
	mf := New("copilot", root, "1.0", true)
	if _, err := mf.RecordFile("src/x.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := mf.RecordFile("y.txt", []byte("world")); err != nil {
		t.Fatal(err)
	}
	p, err := mf.Save()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("manifest not written: %v", err)
	}

	loaded, err := Load("copilot", root, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.files.keys, []string{"src/x.txt", "y.txt"}) {
		t.Fatalf("order not preserved: %v", loaded.files.keys)
	}
	if loaded.Version() != "1.0" {
		t.Fatalf("version mismatch: %q", loaded.Version())
	}
	mod, err := loaded.CheckModified()
	if err != nil {
		t.Fatal(err)
	}
	if len(mod) != 0 {
		t.Fatalf("unexpected modified: %v", mod)
	}
	// Modify a file then re-check.
	if err := os.WriteFile(filepath.Join(root, "y.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	mod, _ = loaded.CheckModified()
	if !reflect.DeepEqual(mod, []string{"y.txt"}) {
		t.Fatalf("expected y.txt modified, got %v", mod)
	}
}

func TestRecordFileEscapeRejected(t *testing.T) {
	root := t.TempDir()
	mf := New("copilot", root, "1.0", true)
	_, err := mf.RecordFile("../evil", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "outside the project root") {
		t.Fatalf("expected escape error, got %v", err)
	}
}

func TestUninstallRemovesUnmodified(t *testing.T) {
	root := t.TempDir()
	mf := New("copilot", root, "1.0", true)
	mf.RecordFile("a/b.txt", []byte("data"))
	mf.Save()

	removed, skipped, err := mf.Uninstall("", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || len(skipped) != 0 {
		t.Fatalf("removed=%v skipped=%v", removed, skipped)
	}
	if _, e := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(e) {
		t.Fatalf("empty parent dir not cleaned up")
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".specify", "integrations")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "copilot.manifest.json"), []byte("not json"), 0o644)
	_, err := Load("copilot", root, true)
	if err == nil || !strings.Contains(err.Error(), "contains invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}
}
