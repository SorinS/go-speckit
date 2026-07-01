package extensions

import "strings"

// specifierOperators mirrors the PEP 440 operator set used by
// packaging.specifiers, longest-first so prefixes are matched correctly.
var specifierOperators = []string{"===", "~=", "==", "!=", "<=", ">=", "<", ">"}

// isValidSpecifierSet reports whether required parses as a valid
// packaging.specifiers.SpecifierSet. It reproduces the InvalidSpecifier →
// CompatibilityError branch of check_compatibility. An empty set is valid.
func isValidSpecifierSet(required string) bool {
	for _, part := range strings.Split(required, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		op := ""
		for _, o := range specifierOperators {
			if strings.HasPrefix(s, o) {
				op = o
				break
			}
		}
		if op == "" {
			return false
		}
		ver := strings.TrimSpace(s[len(op):])
		if ver == "" {
			return false
		}
		// '===' is arbitrary-string equality: any non-empty operand is valid.
		if op == "===" {
			continue
		}
		// '==' and '!=' allow a trailing '.*' prefix-match wildcard.
		if op == "==" || op == "!=" {
			ver = strings.TrimSuffix(ver, ".*")
			if ver == "" {
				return false
			}
		}
		if !pep440ValidationRE.MatchString(strings.ToLower(ver)) {
			return false
		}
		// '~=' requires at least two release components (X.Y).
		if op == "~=" {
			release := ver
			if plus := strings.IndexByte(release, '+'); plus >= 0 {
				release = release[:plus]
			}
			if !strings.Contains(release, ".") {
				return false
			}
		}
	}
	return true
}
