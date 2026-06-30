// ports src/specify_cli/_utils.py (version_satisfies and the PEP 440 subset it
// relies on from the `packaging` library).
package util

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// VersionSatisfies reports whether current satisfies the required specifier set
// (e.g. ">=0.1.0,<2.0.0"). Prereleases are allowed. Any parse error (invalid
// version or invalid specifier) yields false, mirroring the Python behavior of
// catching InvalidVersion/InvalidSpecifier and returning False.
func VersionSatisfies(current, required string) bool {
	cur, ok := parseVersion(current)
	if !ok {
		return false
	}
	specs, ok := parseSpecifierSet(required)
	if !ok {
		return false
	}
	for _, s := range specs {
		if !s.contains(cur, current) {
			return false
		}
	}
	return true
}

// pep440Version is the subset of a PEP 440 version we need for comparison.
type pep440Version struct {
	epoch   int
	release []int
	// preL is the prerelease tier: -1 = none, 0 = a, 1 = b, 2 = rc.
	preL    int
	preN    int
	hasPost bool
	post    int
	hasDev  bool
	dev     int
	local   string // normalized local segment, "" if none
}

var versionRE = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?([-_.]?dev[-_.]?\d*)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

var preLetterRE = regexp.MustCompile(`[-_.]?([a-z]+)[-_.]?(\d*)`)

func parseVersion(s string) (pep440Version, bool) {
	v := pep440Version{preL: -1}
	t := strings.ToLower(strings.TrimSpace(s))
	m := versionRE.FindStringSubmatch(t)
	if m == nil {
		return v, false
	}
	// epoch
	if m[1] != "" {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return v, false
		}
		v.epoch = n
	}
	// release
	for _, part := range strings.Split(m[2], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return v, false
		}
		v.release = append(v.release, n)
	}
	// pre
	if m[3] != "" {
		sm := preLetterRE.FindStringSubmatch(m[3])
		if sm != nil {
			v.preL = normalizePreLetter(sm[1])
			v.preN = digitsOrZero(sm[2])
		}
	}
	// post
	if m[4] != "" {
		v.hasPost = true
		v.post = digitsOrZero(m[4])
	}
	// dev
	if m[5] != "" {
		v.hasDev = true
		v.dev = digitsOrZero(m[5])
	}
	// local
	if m[6] != "" {
		v.local = m[6]
	}
	return v, true
}

func normalizePreLetter(letter string) int {
	switch letter {
	case "a", "alpha":
		return 0
	case "b", "beta":
		return 1
	case "c", "rc", "pre", "preview":
		return 2
	default:
		return 2
	}
}

var digitsRE = regexp.MustCompile(`\d+`)

func digitsOrZero(s string) int {
	d := digitsRE.FindString(s)
	if d == "" {
		return 0
	}
	n, _ := strconv.Atoi(d)
	return n
}

func (v pep440Version) isPrerelease() bool  { return v.preL >= 0 || v.hasDev }
func (v pep440Version) isPostrelease() bool { return v.hasPost }

// public returns the version with any local segment stripped.
func (v pep440Version) public() pep440Version {
	v.local = ""
	return v
}

func stripTrailingZeros(r []int) []int {
	i := len(r)
	for i > 0 && r[i-1] == 0 {
		i--
	}
	return r[:i]
}

func compareReleases(a, b []int) int {
	ra := stripTrailingZeros(a)
	rb := stripTrailingZeros(b)
	n := len(ra)
	if len(rb) > n {
		n = len(rb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(ra) {
			va = ra[i]
		}
		if i < len(rb) {
			vb = rb[i]
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// compareBase compares epoch + release only (the PEP 440 base_version).
func compareBase(a, b pep440Version) int {
	if c := cmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	return compareReleases(a.release, b.release)
}

// compareVer implements the full PEP 440 ordering (the packaging _cmpkey).
func compareVer(a, b pep440Version) int {
	if c := cmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	if c := compareReleases(a.release, b.release); c != 0 {
		return c
	}
	// pre tier: dev-only (no pre/post) sorts first, then real pre, then "no pre".
	if c := cmpInt(preTier(a), preTier(b)); c != 0 {
		return c
	}
	if preTier(a) == 0 { // both have a real prerelease
		if c := cmpInt(a.preL, b.preL); c != 0 {
			return c
		}
		if c := cmpInt(a.preN, b.preN); c != 0 {
			return c
		}
	}
	// post: absent sorts before present (NegativeInfinity); post values >= 0.
	pa, pb := -1, -1
	if a.hasPost {
		pa = a.post
	}
	if b.hasPost {
		pb = b.post
	}
	if c := cmpInt(pa, pb); c != 0 {
		return c
	}
	// dev: absent sorts after present (Infinity).
	da, db := math.MaxInt, math.MaxInt
	if a.hasDev {
		da = a.dev
	}
	if b.hasDev {
		db = b.dev
	}
	if c := cmpInt(da, db); c != 0 {
		return c
	}
	// local: absent sorts before present.
	return compareLocal(a.local, b.local)
}

// preTier returns -1 for a dev-only release (NegativeInfinity), 0 for a real
// prerelease, and 1 for "no prerelease" (Infinity).
func preTier(v pep440Version) int {
	if v.preL < 0 && !v.hasPost && v.hasDev {
		return -1
	}
	if v.preL < 0 {
		return 1
	}
	return 0
}

func compareLocal(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	return strings.Compare(a, b)
}

// specifier is a single version constraint such as ">=0.1.0".
type specifier struct {
	op      string
	version string
}

func parseSpecifierSet(required string) ([]specifier, bool) {
	var specs []specifier
	for _, raw := range strings.Split(required, ",") {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		spec, ok := parseSpecifier(s)
		if !ok {
			return nil, false
		}
		specs = append(specs, spec)
	}
	return specs, true
}

// operators ordered longest-first so prefixes don't shadow longer operators.
var specOperators = []string{"===", "~=", "==", "!=", "<=", ">=", "<", ">"}

func parseSpecifier(s string) (specifier, bool) {
	for _, op := range specOperators {
		if strings.HasPrefix(s, op) {
			ver := strings.TrimSpace(s[len(op):])
			if ver == "" {
				return specifier{}, false
			}
			// Wildcards are only valid with == and !=.
			if strings.HasSuffix(ver, ".*") && op != "==" && op != "!=" {
				return specifier{}, false
			}
			if op != "===" && !strings.HasSuffix(ver, ".*") {
				if _, ok := parseVersion(ver); !ok {
					return specifier{}, false
				}
			}
			return specifier{op: op, version: ver}, true
		}
	}
	return specifier{}, false
}

func (s specifier) contains(prospective pep440Version, rawProspective string) bool {
	switch s.op {
	case "===":
		return strings.TrimSpace(rawProspective) == s.version
	case "==":
		return equalCompare(prospective, s.version)
	case "!=":
		return !equalCompare(prospective, s.version)
	case "<=":
		spec, ok := parseVersion(s.version)
		if !ok {
			return false
		}
		return compareVer(prospective.public(), spec) <= 0
	case ">=":
		spec, ok := parseVersion(s.version)
		if !ok {
			return false
		}
		return compareVer(prospective.public(), spec) >= 0
	case "<":
		return lessThan(prospective, s.version)
	case ">":
		return greaterThan(prospective, s.version)
	case "~=":
		return compatibleRelease(prospective, s.version)
	}
	return false
}

func equalCompare(prospective pep440Version, specStr string) bool {
	if strings.HasSuffix(specStr, ".*") {
		spec, ok := parseVersion(strings.TrimSuffix(specStr, ".*"))
		if !ok {
			return false
		}
		if prospective.epoch != spec.epoch {
			return false
		}
		for i, c := range spec.release {
			pv := 0
			if i < len(prospective.release) {
				pv = prospective.release[i]
			}
			if pv != c {
				return false
			}
		}
		return true
	}
	spec, ok := parseVersion(specStr)
	if !ok {
		return false
	}
	if spec.local == "" {
		return compareVer(prospective.public(), spec) == 0
	}
	return compareVer(prospective, spec) == 0
}

func lessThan(prospective pep440Version, specStr string) bool {
	spec, ok := parseVersion(specStr)
	if !ok {
		return false
	}
	if !(compareVer(prospective, spec) < 0) {
		return false
	}
	// A version less than the spec but a prerelease of the same release is not
	// "less than" unless the spec itself names a prerelease.
	if !spec.isPrerelease() && prospective.isPrerelease() {
		if compareBase(prospective, spec) == 0 {
			return false
		}
	}
	return true
}

func greaterThan(prospective pep440Version, specStr string) bool {
	spec, ok := parseVersion(specStr)
	if !ok {
		return false
	}
	if !(compareVer(prospective, spec) > 0) {
		return false
	}
	if !spec.isPostrelease() && prospective.isPostrelease() {
		if compareBase(prospective, spec) == 0 {
			return false
		}
	}
	if prospective.local != "" {
		if compareBase(prospective, spec) == 0 {
			return false
		}
	}
	return true
}

func compatibleRelease(prospective pep440Version, specStr string) bool {
	spec, ok := parseVersion(specStr)
	if !ok || len(spec.release) < 2 {
		return false
	}
	if compareVer(prospective.public(), spec) < 0 {
		return false
	}
	// Build the prefix wildcard from all but the last release component.
	parts := make([]string, 0, len(spec.release)-1)
	for _, r := range spec.release[:len(spec.release)-1] {
		parts = append(parts, strconv.Itoa(r))
	}
	return equalCompare(prospective, strings.Join(parts, ".")+".*")
}
