package intcatalog

import (
	"regexp"
	"strings"
)

// isValidPEP440 reports whether s parses as a PEP 440 version, mirroring
// packaging.version.Version(s) not raising InvalidVersion. The pattern is the
// same faithful subset used by internal/util (packaging's VERSION_PATTERN),
// matched case-insensitively against a trimmed, lowercased input.
func isValidPEP440(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	return pep440RE.MatchString(t)
}

var pep440RE = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?([-_.]?dev[-_.]?\d*)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)
