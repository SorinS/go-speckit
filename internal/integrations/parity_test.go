package integrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"github.com/sorins/go-speckit/internal/version"
)

// TestScaffoldParity exercises each format's Setup against the golden reference
// scaffolds produced by the Python `specify init` (testdata/golden/scaffold).
// This is the hard parity target: SKILL.md / TOML / YAML / Markdown command
// files must be byte-for-byte identical to the Python tool's output.
func TestScaffoldParity(t *testing.T) {
	// Discover every golden scaffold (testdata/golden/scaffold/proj-<key>).
	scaffoldRoot := filepath.Join("..", "..", "testdata", "golden", "scaffold")
	entries, err := os.ReadDir(scaffoldRoot)
	if err != nil {
		t.Fatalf("read scaffold golden dir: %v", err)
	}
	var agentsToTest []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "proj-") {
			agentsToTest = append(agentsToTest, strings.TrimPrefix(e.Name(), "proj-"))
		}
	}
	if len(agentsToTest) == 0 {
		t.Fatal("no golden scaffolds found")
	}

	for _, key := range agentsToTest {
		t.Run(key, func(t *testing.T) {
			integ := For(key)
			if integ == nil {
				t.Fatalf("no integration for %q", key)
			}
			// Hermetic HOME so home-global integrations (e.g. hermes, which
			// installs to ~/.hermes/skills) never touch the real home dir.
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			root := t.TempDir()
			// macOS symlinks /var → /private/var; resolve so the root matches
			// the manifest's resolved project_root and the escape guard passes.
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			m := manifest.New(key, root, version.SpeckitVersion, true)
			created, err := integ.Setup(integ, root, m, SetupOpts{ScriptType: "sh"})
			if err != nil {
				t.Fatalf("Setup(%s): %v", key, err)
			}
			if len(created) == 0 {
				t.Fatalf("Setup(%s) created no files", key)
			}

			goldenRoot := filepath.Join("..", "..", "testdata", "golden", "scaffold", "proj-"+key)
			inRoot := 0
			for _, abs := range created {
				rel, err := filepath.Rel(root, abs)
				if err != nil {
					t.Fatalf("rel(%s): %v", abs, err)
				}
				// Files written outside the project root are home-global
				// installs (hermes → ~/.hermes/skills); those are validated
				// separately against a dedicated golden. Skip here.
				if strings.HasPrefix(rel, "..") {
					continue
				}
				inRoot++
				got, err := os.ReadFile(abs)
				if err != nil {
					t.Fatalf("read created %s: %v", rel, err)
				}
				want, err := os.ReadFile(filepath.Join(goldenRoot, rel))
				if err != nil {
					t.Errorf("%s: no golden counterpart for %s (%v)", key, rel, err)
					continue
				}
				if string(got) != string(want) {
					t.Errorf("%s: %s differs from golden\n%s", key, rel, firstDiff(string(want), string(got)))
				}
			}
			// hermes installs everything to ~/.hermes (0 in-root command files
			// besides an empty marker dir); its content is checked below.
			if inRoot == 0 && key != "hermes" {
				t.Errorf("%s: Setup created no in-project files", key)
			}
		})
	}
}

// TestHermesHomeParity validates the home-global skills hermes installs to
// ~/.hermes/skills against a golden captured from the Python tool with an
// isolated HOME. Mirrors HermesIntegration.setup writing to Path.home().
func TestHermesHomeParity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// Note: do NOT resolve `home` — hermes computes ~/.hermes from $HOME
	// verbatim (unresolved), so homeSkills below must use the same value.
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	integ := For("hermes")
	m := manifest.New("hermes", root, version.SpeckitVersion, true)
	created, err := integ.Setup(integ, root, m, SetupOpts{ScriptType: "sh"})
	if err != nil {
		t.Fatalf("Setup(hermes): %v", err)
	}
	goldenSkills := filepath.Join("..", "..", "testdata", "golden", "hermes-home", "skills")
	homeSkills := filepath.Join(home, ".hermes", "skills")
	checked := 0
	for _, abs := range created {
		rel, err := filepath.Rel(homeSkills, abs)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue // not a home-skills file
		}
		checked++
		got, _ := os.ReadFile(abs)
		want, err := os.ReadFile(filepath.Join(goldenSkills, rel))
		if err != nil {
			t.Errorf("hermes: no golden for %s", rel)
			continue
		}
		if string(got) != string(want) {
			t.Errorf("hermes home skill %s differs\n%s", rel, firstDiff(string(want), string(got)))
		}
	}
	if checked == 0 {
		t.Error("hermes: no home skills validated")
	}
}

// firstDiff returns a short description of the first line that differs.
func firstDiff(want, got string) string {
	wl := strings.Split(want, "\n")
	gl := strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			return "  line " + itoa(i+1) + ":\n    want: " + quote(w) + "\n     got: " + quote(g)
		}
	}
	return "  (differ only in trailing bytes/length)"
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	neg := i < 0
	if neg {
		i = -i
	}
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func quote(s string) string {
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return "\"" + s + "\""
}
