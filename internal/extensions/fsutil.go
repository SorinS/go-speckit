package extensions

import (
	"os"
	"path/filepath"
	"strings"
)

// resolvePath returns an absolute, lexically-cleaned path, approximating
// pathlib.Path.resolve(strict=False) for containment checks.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

// isRelativeToLexical reports whether p is at or under base, lexically.
func isRelativeToLexical(p, base string) bool {
	p = filepath.Clean(p)
	base = filepath.Clean(base)
	if p == base {
		return true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	return true
}

// ensureInside returns an error when candidate escapes base (lexically). Ports
// the CommandRegistrar._ensure_inside guard used by the skills writer.
func ensureInside(candidate, base string) error {
	if !isRelativeToLexical(filepath.Clean(candidate), filepath.Clean(base)) {
		return NewValidationError("Output path " + candidate + " escapes directory " + base)
	}
	return nil
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func lexistsPath(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func isSymlink(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}
