package extensions

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ignoreFunc mirrors the callable shutil.copytree accepts: given a directory and
// its entry names, it returns the set of names to skip.
type ignoreFunc func(directory string, entries []string) map[string]bool

// loadExtensionIgnore loads .extensionignore and returns an ignore function for
// copytree, or nil when no such file exists. Ports
// ExtensionManager._load_extensionignore.
//
// Pattern semantics mirror .gitignore. The matcher here is a pragmatic port of
// pathspec.GitIgnoreSpec covering the documented syntax (comments, blanks, '*',
// '**', '?', trailing-'/' dir-only, '/'-anchoring, '!' negation); it may diverge
// from pathspec on exotic patterns.
func loadExtensionIgnore(sourceDir string) (ignoreFunc, error) {
	ignoreFile := filepath.Join(sourceDir, ".extensionignore")
	if !pathExists(ignoreFile) {
		return nil, nil
	}

	raw, err := os.ReadFile(ignoreFile)
	if err != nil {
		return nil, NewValidationError(".extensionignore is not valid UTF-8: " + ignoreFile)
	}

	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	normalised := []string{}
	for _, line := range lines {
		stripped := strings.TrimSpace(line)
		if stripped != "" && !strings.HasPrefix(stripped, "#") {
			normalised = append(normalised, strings.ReplaceAll(stripped, `\`, "/"))
		} else {
			normalised = append(normalised, line)
		}
	}
	normalised = append(normalised, ".extensionignore")

	spec := compileGitignore(normalised)

	return func(directory string, entries []string) map[string]bool {
		ignored := map[string]bool{}
		relDir, err := filepath.Rel(sourceDir, directory)
		if err != nil {
			relDir = "."
		}
		for _, entry := range entries {
			var relPath string
			if relDir != "." {
				relPath = filepath.Join(relDir, entry)
			} else {
				relPath = entry
			}
			relPathFwd := filepath.ToSlash(relPath)

			entryFull := filepath.Join(directory, entry)
			if isDir(entryFull) {
				if spec.matchFile(relPathFwd + "/") {
					ignored[entry] = true
				}
			} else {
				if spec.matchFile(relPathFwd) {
					ignored[entry] = true
				}
			}
		}
		return ignored
	}, nil
}

// gitignoreSpec is a compiled list of gitignore patterns evaluated in order.
type gitignoreSpec struct {
	patterns []ignorePattern
}

type ignorePattern struct {
	negate  bool
	dirOnly bool
	re      *regexp.Regexp
}

func compileGitignore(lines []string) *gitignoreSpec {
	spec := &gitignoreSpec{}
	for _, line := range lines {
		stripped := strings.TrimSpace(line)
		if stripped == "" || strings.HasPrefix(stripped, "#") {
			continue
		}
		p, ok := compileIgnorePattern(stripped)
		if ok {
			spec.patterns = append(spec.patterns, p)
		}
	}
	return spec
}

func compileIgnorePattern(pat string) (ignorePattern, bool) {
	negate := false
	if strings.HasPrefix(pat, "!") {
		negate = true
		pat = pat[1:]
	}
	dirOnly := false
	if strings.HasSuffix(pat, "/") {
		dirOnly = true
		pat = strings.TrimSuffix(pat, "/")
	}
	if pat == "" {
		return ignorePattern{}, false
	}

	anchored := strings.Contains(strings.TrimSuffix(pat, "/"), "/")
	trimmed := strings.TrimPrefix(pat, "/")

	re := globToRegex(trimmed, anchored)
	compiled, err := regexp.Compile(re)
	if err != nil {
		return ignorePattern{}, false
	}
	return ignorePattern{negate: negate, dirOnly: dirOnly, re: compiled}, true
}

// globToRegex converts a gitignore glob into a regular expression matching a
// forward-slashed relative path.
func globToRegex(glob string, anchored bool) string {
	var b strings.Builder
	if anchored {
		b.WriteString(`^`)
	} else {
		b.WriteString(`(?:^|.*/)`)
	}

	i := 0
	for i < len(glob) {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				// '**' matches across directory boundaries.
				i += 2
				if i < len(glob) && glob[i] == '/' {
					b.WriteString(`(?:.*/)?`)
					i++
				} else {
					b.WriteString(`.*`)
				}
				continue
			}
			b.WriteString(`[^/]*`)
		case '?':
			b.WriteString(`[^/]`)
		case '.', '+', '(', ')', '|', '^', '$', '{', '}', '[', ']', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
		i++
	}
	// Match the path itself and anything beneath it.
	b.WriteString(`(?:/.*)?$`)
	return b.String()
}

// matchFile reports whether path is ignored, applying negation ordering. path is
// forward-slashed; directory paths end with '/'.
func (s *gitignoreSpec) matchFile(path string) bool {
	isDirPath := strings.HasSuffix(path, "/")
	clean := strings.TrimSuffix(path, "/")

	ignored := false
	for _, p := range s.patterns {
		if p.dirOnly && !isDirPath {
			continue
		}
		if p.re.MatchString(clean) {
			ignored = !p.negate
		}
	}
	return ignored
}

// copyTree recursively copies src to dst, honoring an optional ignore function.
// Ports the shutil.copytree(src, dst, ignore=...) call in install_from_directory
// (symlinks followed, metadata best-effort).
func copyTree(src, dst string, ignore ignoreFunc) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
		return err
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}

	skip := map[string]bool{}
	if ignore != nil {
		skip = ignore(src, names)
	}

	for _, name := range names {
		if skip[name] {
			continue
		}
		srcPath := filepath.Join(src, name)
		dstPath := filepath.Join(dst, name)
		if isDir(srcPath) {
			if err := copyTree(srcPath, dstPath, ignore); err != nil {
				return err
			}
		} else {
			if err := copyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
