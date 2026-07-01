package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestInitScaffoldParity runs `init proj --integration <agent> --script sh
// --ignore-agent-tools` in a fresh temp directory and asserts the generated
// project tree matches the Python golden scaffold under
// testdata/golden/scaffold/proj-<agent> file-by-file.
//
// Comparison policy (mirrors the manual parity harness):
//
//   - .specify/integrations/*.manifest.json and
//     .specify/workflows/workflow-registry.json carry dynamic content and are
//     compared as parsed JSON after normalizing the installed_at / updated_at /
//     installedAt timestamp VALUES to a constant. The parsed-JSON comparison is
//     also order-insensitive for object keys: Go's embed.FS enumerates bundled
//     assets in sorted order while the Python generator recorded them in the
//     source directory's (unsorted) readdir order, so the manifest "files" map
//     key ORDER differs. That ordering is non-deterministic upstream (it depends
//     on the generating filesystem), so — exactly like the timestamps — it is
//     normalized away rather than asserted.
//   - Every other file must match byte-for-byte.
func TestInitScaffoldParity(t *testing.T) {
	for _, agent := range []string{"claude", "gemini"} {
		agent := agent
		t.Run(agent, func(t *testing.T) {
			// Resolve the golden root to an absolute path BEFORE t.Chdir moves
			// the working directory; the test binary runs with cwd set to the
			// package directory (internal/cli).
			pkgDir, err := os.Getwd()
			if err != nil {
				t.Fatalf("getwd: %v", err)
			}
			goldRoot := filepath.Join(pkgDir, "..", "..", "testdata", "golden", "scaffold", "proj-"+agent)

			work := t.TempDir()
			// Keep the run hermetic: a per-test HOME (belt-and-suspenders; the
			// two agents exercised here do not write outside the project).
			t.Setenv("HOME", filepath.Join(work, "home"))
			if err := os.MkdirAll(filepath.Join(work, "home"), 0o777); err != nil {
				t.Fatalf("mkdir home: %v", err)
			}
			t.Chdir(work)

			_ = captureStdout(t, func() {
				runCmd("init", "proj", "--integration", agent, "--script", "sh", "--ignore-agent-tools")
			})

			actRoot := filepath.Join(work, "proj")
			compareScaffoldTree(t, goldRoot, actRoot)
		})
	}
}

// compareScaffoldTree walks both trees and compares every file per the policy
// documented on TestInitScaffoldParity.
func compareScaffoldTree(t *testing.T, goldRoot, actRoot string) {
	t.Helper()
	gold := relFileSet(t, goldRoot)
	act := relFileSet(t, actRoot)

	for rel := range gold {
		if !act[rel] {
			t.Errorf("missing file in generated tree: %s", rel)
		}
	}
	for rel := range act {
		if !gold[rel] {
			t.Errorf("unexpected extra file in generated tree: %s", rel)
		}
	}

	for rel := range gold {
		if !act[rel] {
			continue
		}
		gp := filepath.Join(goldRoot, rel)
		ap := filepath.Join(actRoot, rel)
		if isDynamicJSON(rel) {
			gn, err := normalizedManifest(gp)
			if err != nil {
				t.Errorf("%s: parse golden JSON: %v", rel, err)
				continue
			}
			an, err := normalizedManifest(ap)
			if err != nil {
				t.Errorf("%s: parse generated JSON: %v", rel, err)
				continue
			}
			if !reflect.DeepEqual(gn, an) {
				t.Errorf("JSON content differs (timestamp/order-normalized): %s", rel)
			}
			continue
		}
		gb, err := os.ReadFile(gp)
		if err != nil {
			t.Errorf("read golden %s: %v", rel, err)
			continue
		}
		ab, err := os.ReadFile(ap)
		if err != nil {
			t.Errorf("read generated %s: %v", rel, err)
			continue
		}
		if !bytes.Equal(gb, ab) {
			t.Errorf("byte content differs: %s", rel)
		}
	}
}

// isDynamicJSON reports whether rel is a manifest or workflow-registry file
// whose dynamic (timestamp) content and non-deterministic key order are
// normalized before comparison.
func isDynamicJSON(rel string) bool {
	base := filepath.Base(rel)
	return strings.HasSuffix(base, ".manifest.json") || base == "workflow-registry.json"
}

// normalizedManifest parses a JSON file and replaces every installed_at /
// updated_at / installedAt timestamp value with a constant, returning the
// decoded structure. reflect.DeepEqual over the decoded maps is inherently
// order-insensitive, so callers get both timestamp- and key-order- normalization.
func normalizedManifest(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	scrubTimestamps(v)
	return v, nil
}

func scrubTimestamps(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k := range t {
			switch k {
			case "installed_at", "updated_at", "installedAt":
				t[k] = "TS"
			default:
				scrubTimestamps(t[k])
			}
		}
	case []any:
		for _, e := range t {
			scrubTimestamps(e)
		}
	}
}

// relFileSet returns the set of file paths (relative to root, slash-separated)
// under root, excluding directories.
func relFileSet(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		out[filepath.ToSlash(rel)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
