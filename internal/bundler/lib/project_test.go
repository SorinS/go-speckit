package bundlerlib

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindProjectRoot(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".specify"), 0o755)
	sub := filepath.Join(root, "a", "b")
	os.MkdirAll(sub, 0o755)

	got, ok := FindProjectRoot(sub)
	if !ok {
		t.Fatal("expected to find root")
	}
	if got != resolvePath(root) {
		t.Errorf("root=%q want %q", got, resolvePath(root))
	}

	// No .specify anywhere below a clean temp dir.
	empty := t.TempDir()
	if _, ok := FindProjectRoot(empty); ok {
		t.Error("did not expect a root")
	}
}

func TestFindProjectRootSymlinkRejected(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	os.MkdirAll(realDir, 0o755)
	// .specify is a symlink to a real dir -> must be rejected.
	if err := os.Symlink(realDir, filepath.Join(root, ".specify")); err != nil {
		t.Skip("symlink not supported")
	}
	if _, ok := FindProjectRoot(root); ok {
		t.Error("symlinked .specify must not be accepted as project root")
	}
}

func TestRequireProjectRootError(t *testing.T) {
	_, err := RequireProjectRoot(t.TempDir())
	if err == nil {
		t.Fatal("expected error")
	}
	want := "Not a Spec Kit project (no .specify/ directory). Run 'specify bundle init' or 'specify init' first."
	if err.Error() != want {
		t.Errorf("msg=%q want %q", err.Error(), want)
	}
}

func TestActiveIntegration(t *testing.T) {
	root := t.TempDir()
	specify := filepath.Join(root, ".specify")
	os.MkdirAll(specify, 0o755)
	marker := filepath.Join(specify, "integration.json")

	os.WriteFile(marker, []byte(`{"integration": "claude"}`), 0o644)
	if got, ok := ActiveIntegration(root); !ok || got != "claude" {
		t.Errorf("got %q,%v want claude,true", got, ok)
	}

	// falls back to "id" then "active"
	os.WriteFile(marker, []byte(`{"id": "copilot"}`), 0o644)
	if got, ok := ActiveIntegration(root); !ok || got != "copilot" {
		t.Errorf("id fallback got %q,%v", got, ok)
	}
	os.WriteFile(marker, []byte(`{"active": "gemini"}`), 0o644)
	if got, ok := ActiveIntegration(root); !ok || got != "gemini" {
		t.Errorf("active fallback got %q,%v", got, ok)
	}

	// empty string / missing -> not determinable
	os.WriteFile(marker, []byte(`{"integration": ""}`), 0o644)
	if _, ok := ActiveIntegration(root); ok {
		t.Error("empty string must be not-determinable")
	}
	os.Remove(marker)
	if _, ok := ActiveIntegration(root); ok {
		t.Error("missing marker must be not-determinable")
	}
	// invalid JSON -> not determinable
	os.WriteFile(marker, []byte(`{not json`), 0o644)
	if _, ok := ActiveIntegration(root); ok {
		t.Error("invalid json must be not-determinable")
	}
}
