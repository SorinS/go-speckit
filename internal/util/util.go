// Package util ports src/specify_cli/_utils.py — system utilities for
// subprocess execution, tool detection, JSON/YAML serialization, path-safety
// policy, and version-specifier evaluation.
package util

import (
	"bytes"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// RelativeExtensionPathViolation returns why value is unsafe as an
// extension-relative "file" path, or "" when it is acceptable.
//
// Ports relative_extension_path_violation. The value must be a non-empty string
// with no leading/trailing whitespace, no absolute/anchored form, and no ".."
// traversal. It is evaluated under both POSIX and Windows path semantics, so a
// Windows drive-relative form like "C:foo" (anchored but not absolute) and UNC
// forms are rejected alongside POSIX-absolute paths and ".." segments.
func RelativeExtensionPathViolation(value any) string {
	s, ok := value.(string)
	if !ok || s == "" {
		return "must be a non-empty string"
	}
	if strings.TrimSpace(s) != s {
		return "must not have leading or trailing whitespace"
	}
	if posixAnchor(s) || winAnchor(s) || hasDotDot(s, "/") || hasDotDot(strings.ReplaceAll(s, "/", `\`), `\`) {
		return "must be a relative path within the extension directory " +
			"(no absolute paths, drive letters, or '..' segments)"
	}
	return ""
}

// posixAnchor reports whether value has a non-empty PurePosixPath anchor.
func posixAnchor(value string) bool {
	return strings.HasPrefix(value, "/")
}

// winAnchor reports whether value has a non-empty PureWindowsPath anchor:
// a rooted path (leading "/" or "\\", which also covers UNC), or a drive form
// where the second character is ":" (e.g. "C:foo" or "C:\\foo").
func winAnchor(value string) bool {
	norm := strings.ReplaceAll(value, "/", `\`)
	if strings.HasPrefix(norm, `\`) {
		return true
	}
	return len(norm) >= 2 && norm[1] == ':'
}

// hasDotDot reports whether any sep-separated segment of value is "..".
func hasDotDot(value, sep string) bool {
	for _, seg := range strings.Split(value, sep) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// FrontmatterField is a single ordered key/value pair for frontmatter.
type FrontmatterField struct {
	Key   string
	Value any
}

// OrderedFrontmatter is an insertion-ordered mapping for DumpFrontmatter. It
// stands in for the Python dict whose order is preserved by sort_keys=False
// (a Go map would be emitted in sorted key order by yaml.v3).
type OrderedFrontmatter []FrontmatterField

// MarshalYAML emits the fields as a YAML mapping node in insertion order.
func (o OrderedFrontmatter) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, f := range o {
		key := &yaml.Node{}
		if err := key.Encode(f.Key); err != nil {
			return nil, err
		}
		val := &yaml.Node{}
		if err := val.Encode(f.Value); err != nil {
			return nil, err
		}
		node.Content = append(node.Content, key, val)
	}
	return node, nil
}

// DumpFrontmatter serializes skill/command frontmatter to a YAML string.
//
// Ports dump_frontmatter: yaml.safe_dump(data, sort_keys=False,
// allow_unicode=True).strip(). Key order is preserved when data is an ordered
// structure such as OrderedFrontmatter or a *yaml.Node (a plain Go map would be
// emitted in sorted key order by yaml.v3, dropping insertion order). Unicode is
// preserved (not escaped). Returns "" if serialization fails.
func DumpFrontmatter(data any) string {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(data); err != nil {
		_ = enc.Close()
		return ""
	}
	if err := enc.Close(); err != nil {
		return ""
	}
	return strings.TrimSpace(buf.String())
}

// DisplayProjectPath returns a stable POSIX-style display path for path under
// projectRoot. Ports _display_project_path.
//
// If path is absolute and lies under projectRoot, the project-relative portion
// is returned; otherwise (relative input, or absolute outside the root) the
// path is returned as-is in POSIX form. The Python fallback that resolves
// symlinks before relativizing is approximated with filepath.Abs cleaning.
func DisplayProjectPath(projectRoot, path string) string {
	if !filepath.IsAbs(path) {
		return toPosixDisplay(path)
	}
	if rel, ok := relativeTo(path, projectRoot); ok {
		return rel
	}
	// ValueError branch: resolve both and retry.
	absPath, err1 := filepath.Abs(path)
	absRoot, err2 := filepath.Abs(projectRoot)
	if err1 == nil && err2 == nil {
		if rel, ok := relativeTo(absPath, absRoot); ok {
			return rel
		}
	}
	return toPosixDisplay(path)
}

// relativeTo mimics pathlib.PurePath.relative_to: base must be a path-component
// prefix of p (no ".." is introduced). Returns the POSIX-style remainder.
func relativeTo(p, base string) (string, bool) {
	pp := splitComponents(p)
	bb := splitComponents(base)
	if len(bb) > len(pp) {
		return "", false
	}
	for i := range bb {
		if pp[i] != bb[i] {
			return "", false
		}
	}
	rest := pp[len(bb):]
	if len(rest) == 0 {
		return ".", true
	}
	return strings.Join(rest, "/"), true
}

// splitComponents splits a path into pathlib-style components: a leading "/" (or
// drive/root) anchor followed by the meaningful segments, dropping "." and empty
// segments while preserving "..".
func splitComponents(p string) []string {
	norm := strings.ReplaceAll(p, `\`, "/")
	var out []string
	if strings.HasPrefix(norm, "/") {
		out = append(out, "/")
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

// toPosixDisplay returns path in pathlib.PurePath.as_posix form: backslashes
// become forward slashes and "." / redundant separators are collapsed, while
// ".." segments are preserved.
func toPosixDisplay(p string) string {
	comps := splitComponents(p)
	if len(comps) == 0 {
		return "."
	}
	if comps[0] == "/" {
		if len(comps) == 1 {
			return "/"
		}
		return "/" + strings.Join(comps[1:], "/")
	}
	return strings.Join(comps, "/")
}
