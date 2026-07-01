// Standalone validity checks for a bare PEP 440 version and a specifier set.
//
// Python's manifest validation calls pkg_version.Version(v) (raise on invalid)
// and check_compatibility calls SpecifierSet(required) (raise InvalidSpecifier).
// These are validity predicates distinct from util.VersionSatisfies (which only
// answers "does current satisfy required", swallowing invalidity as False). The
// grammar mirrors internal/util/version.go, whose parser is unexported.
package presets

import (
	"regexp"
	"strings"
)

// versionRE mirrors internal/util/version.go's PEP 440 subset regex.
var versionRE = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?([-_.]?dev[-_.]?\d*)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

// isValidVersion reports whether s parses as a PEP 440 version (packaging's
// Version(s) would not raise InvalidVersion).
func isValidVersion(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	return versionRE.MatchString(t)
}

// specOperators are ordered longest-first so prefixes don't shadow longer ops.
var specOperators = []string{"===", "~=", "==", "!=", "<=", ">=", "<", ">"}

// isValidSpecifierSet reports whether required is a valid PEP 440 specifier set
// (packaging's SpecifierSet(required) would not raise InvalidSpecifier). An
// empty / whitespace-only set is valid.
func isValidSpecifierSet(required string) bool {
	for _, raw := range strings.Split(required, ",") {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if !isValidSpecifier(s) {
			return false
		}
	}
	return true
}

func isValidSpecifier(s string) bool {
	for _, op := range specOperators {
		if strings.HasPrefix(s, op) {
			ver := strings.TrimSpace(s[len(op):])
			if ver == "" {
				return false
			}
			if strings.HasSuffix(ver, ".*") && op != "==" && op != "!=" {
				return false
			}
			if op != "===" && !strings.HasSuffix(ver, ".*") {
				if !isValidVersion(ver) {
					return false
				}
			}
			return true
		}
	}
	return false
}
