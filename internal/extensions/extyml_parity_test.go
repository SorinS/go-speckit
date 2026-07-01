package extensions

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExtensionsYmlParity installs the bundled git extension's hooks into a
// fresh, hermetic temp project and asserts the generated .specify/extensions.yml
// is byte-for-byte identical to the golden produced by the Python spec-kit CLI.
func TestExtensionsYmlParity(t *testing.T) {
	// Hermetic HOME so no user init options leak into the run.
	home := t.TempDir()
	t.Setenv("HOME", home)

	project := t.TempDir()

	manifestPath := filepath.FromSlash("../assets/core_pack/extensions/git/extension.yml")
	manifest, err := NewExtensionManifest(manifestPath)
	if err != nil {
		t.Fatalf("load bundled git manifest: %v", err)
	}

	he := NewHookExecutor(project)
	if err := he.RegisterHooks(manifest); err != nil {
		t.Fatalf("RegisterHooks: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(project, ".specify", "extensions.yml"))
	if err != nil {
		t.Fatalf("read generated extensions.yml: %v", err)
	}

	goldenPath := filepath.FromSlash("../../testdata/golden/extension-add/extensions.yml")
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}

	if string(got) != string(want) {
		t.Errorf("generated extensions.yml does not match golden\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// TestExtensionsYmlReadBackOrder confirms requirement B's read-back path: when
// GetProjectConfig loads an existing multi-event extensions.yml, the event
// declaration order is preserved (via topMappingKeyOrder) so a re-dump is
// byte-identical to the source. The install-from-empty parity test never
// exercises this because it starts from hooks: {}.
func TestExtensionsYmlReadBackOrder(t *testing.T) {
	goldenPath := filepath.FromSlash("../../testdata/golden/extension-add/extensions.yml")
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}

	project := t.TempDir()
	cfgPath := filepath.Join(project, ".specify", "extensions.yml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(cfgPath, want, 0o644); err != nil {
		t.Fatalf("seed golden: %v", err)
	}

	he := NewHookExecutor(project)
	config := he.GetProjectConfig()
	rendered, err := dumpExtensionsConfig(config)
	if err != nil {
		t.Fatalf("dumpExtensionsConfig: %v", err)
	}

	if rendered != string(want) {
		t.Errorf("read-back re-dump does not match golden (event order not preserved)\n--- got ---\n%s\n--- want ---\n%s", rendered, want)
	}
}
