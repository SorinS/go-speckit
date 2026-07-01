// Ports src/specify_cli/bundler/lib/project.py — Spec Kit project detection and
// active-integration resolution.
package bundlerlib

import (
	"os"
	"path/filepath"

	"github.com/sorins/go-speckit/internal/registrar"
)

// DefaultIntegration ports DEFAULT_INTEGRATION.
const DefaultIntegration = "copilot"

// FindProjectRoot ports find_project_root: return the nearest ancestor (incl.
// start) containing a .specify/ directory, or ok=false. A symlinked .specify is
// not accepted as a project root.
//
// start == "" means the current working directory (mirrors start=None).
func FindProjectRoot(start string) (string, bool) {
	base := start
	if base == "" {
		if wd, err := os.Getwd(); err == nil {
			base = wd
		}
	}
	current := resolvePath(base)
	for _, candidate := range append([]string{current}, ancestors(current)...) {
		marker := filepath.Join(candidate, ".specify")
		// is_dir() and not is_symlink(): a real directory, not a symlink to one.
		// Lstat does not follow the final component, so a symlink is reported as
		// a symlink (skipped) and a real dir is reported as a dir.
		if fi, err := os.Lstat(marker); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if fi.IsDir() {
				return candidate, true
			}
		}
	}
	return "", false
}

// RequireProjectRoot ports require_project_root: return the Spec Kit project
// root or an actionable *BundlerError.
func RequireProjectRoot(start string) (string, error) {
	root, ok := FindProjectRoot(start)
	if !ok {
		return "", newBundlerError(
			"Not a Spec Kit project (no .specify/ directory). " +
				"Run 'specify bundle init' or 'specify init' first.")
	}
	return root, nil
}

// ActiveIntegration ports active_integration: return the project's active
// integration id (recorded in .specify/integration.json during init), if it can
// be determined. ok is false when it cannot (e.g. agnostic, missing, escaping,
// or unparseable).
func ActiveIntegration(projectRoot string) (string, bool) {
	marker := filepath.Join(projectRoot, ".specify", "integration.json")
	// Confine the read: refuse to follow a symlinked or traversal-escaping
	// .specify that resolves outside projectRoot. An escape is "not determinable".
	confined, err := EnsureWithin(projectRoot, marker)
	if err != nil {
		return "", false
	}
	marker = confined
	if !exists(marker) {
		return "", false
	}
	data, err := LoadJSON(marker)
	if err != nil {
		return "", false
	}
	obj, ok := data.(*registrar.OrderedMap)
	if !ok {
		return "", false
	}
	// value = data.get("integration") or data.get("id") or data.get("active")
	value := firstTruthy(obj.GetOr("integration", nil),
		obj.GetOr("id", nil), obj.GetOr("active", nil))
	if s, ok := value.(string); ok && s != "" {
		return s, true
	}
	return "", false
}

// firstTruthy returns the first Python-truthy value, or nil (mirrors `a or b or c`).
func firstTruthy(vals ...any) any {
	for _, v := range vals {
		if pyTruthy(v) {
			return v
		}
	}
	return nil
}

// ancestors returns the ancestor directories of p (mirrors Path.parents), from
// the immediate parent up to the filesystem root.
func ancestors(p string) []string {
	var out []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		out = append(out, parent)
		cur = parent
	}
	return out
}
