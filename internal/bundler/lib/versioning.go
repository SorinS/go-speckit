// Ports src/specify_cli/bundler/lib/versioning.py — SemVer parsing and version
// constraint evaluation.
//
// Python builds on the `packaging` library (Version + SpecifierSet). Go has no
// PEP 440 implementation in the standard library, so this file ports the subset
// of `packaging` reachable through the four public helpers (ParseVersion,
// ParseConstraint, Satisfies, IsSemver): the full PEP 440 version ordering
// (packaging.version._cmpkey) plus every SpecifierSet operator
// (===, ==, ~=, !=, <=, >=, <, >) and its contains() semantics.
//
// Divergence notes (documented for faithfulness):
//   - Error message text on invalid input mirrors packaging's exact strings
//     ("Invalid version: '<v>'" / "Invalid specifier: '<s>'").
//   - PEP 440 local-version segment ordering (the "+local" suffix) is compared
//     with a simplified rule (absent sorts lowest, otherwise lexical on the raw
//     local string). Spec Kit versions and constraints never carry a local
//     segment, so this cannot be reached in practice.
package bundlerlib

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// _PRERELEASE_PATTERN — common SemVer prerelease spellings that PEP 440 rejects
// verbatim, normalized to PEP 440 before parsing (mirrors
// specify_cli._version._normalize_tag).
var prereleasePattern = regexp.MustCompile(
	`(?i)^([0-9]+\.[0-9]+\.[0-9]+)[-.]?(alpha|beta|a|b|rc)[-.]?([0-9]+)(.*)$`)

// normalizeSemver ports _normalize_semver: normalize common SemVer prerelease
// spellings into PEP 440 text.
func normalizeSemver(value string) string {
	text := value
	normalized := text
	if len(text) > 0 && (text[0] == 'v' || text[0] == 'V') {
		normalized = text[1:]
	}
	m := prereleasePattern.FindStringSubmatch(normalized)
	if m == nil {
		return normalized
	}
	base, label, number, rest := m[1], m[2], m[3], m[4]
	pep440Label := strings.ToLower(label)
	switch pep440Label {
	case "alpha":
		pep440Label = "a"
	case "beta":
		pep440Label = "b"
	}
	return base + pep440Label + number + rest
}

// ParseVersion ports parse_version: parse a version string into a comparable
// Version. Returns *BundlerError on invalid input.
func ParseVersion(value string) (Version, error) {
	normalized := normalizeSemver(value)
	v, ok := parsePEP440(normalized)
	if !ok {
		// Mirror packaging.version.InvalidVersion: "Invalid version: '<v>'".
		return Version{}, newBundlerError(fmt.Sprintf(
			"Invalid version '%s': Invalid version: '%s'", value, normalized))
	}
	return v, nil
}

var specifierClause = regexp.MustCompile(`^\s*(===|==|~=|!=|<=|>=|<|>)?\s*(.*?)\s*$`)

// normalizeConstraint ports _normalize_constraint: normalize the version portion
// of each comma-separated clause.
func normalizeConstraint(value string) string {
	var clauses []string
	for _, raw := range strings.Split(value, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		m := specifierClause.FindStringSubmatch(raw)
		operator, version := m[1], m[2]
		clauses = append(clauses, operator+normalizeSemver(version))
	}
	return strings.Join(clauses, ",")
}

// ParseConstraint ports parse_constraint: parse a version constraint such as
// ">=0.9.0" into a SpecifierSet. Returns *BundlerError on invalid input.
func ParseConstraint(value string) (SpecifierSet, error) {
	normalized := normalizeConstraint(value)
	set, badClause, ok := parseSpecifierSet(normalized)
	if !ok {
		// Mirror packaging.specifiers.InvalidSpecifier: "Invalid specifier: '<s>'".
		return SpecifierSet{}, newBundlerError(fmt.Sprintf(
			"Invalid version constraint '%s': Invalid specifier: '%s'", value, badClause))
	}
	return set, nil
}

// Satisfies ports satisfies: return true if installed satisfies constraint.
// Pre-releases are allowed so a dev/pre build of Spec Kit still counts.
func Satisfies(installed, constraint string) (bool, error) {
	spec, err := ParseConstraint(constraint)
	if err != nil {
		return false, err
	}
	version, err := ParseVersion(installed)
	if err != nil {
		return false, err
	}
	return spec.Contains(version), nil
}

// _SEMVER_RE — a full MAJOR.MINOR.PATCH SemVer string (stricter than
// packaging.version.Version, which also accepts "1" or "1.0").
var semverRe = regexp.MustCompile(
	`^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)` +
		`(?:-(?:(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)` +
		`(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
		`(?:\+(?:[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)

// IsSemver ports is_semver: true only for a full MAJOR.MINOR.PATCH SemVer
// string. An optional leading v/V is tolerated (mirrors normalizeSemver).
func IsSemver(value string) bool {
	core := value
	if len(value) > 0 && (value[0] == 'v' || value[0] == 'V') {
		core = value[1:]
	}
	return semverRe.MatchString(core)
}

// ---------------------------------------------------------------------------
// PEP 440 Version (port of packaging.version.Version)
// ---------------------------------------------------------------------------

// Version is a parsed, comparable PEP 440 version.
type Version struct {
	epoch     int
	release   []int
	hasPre    bool
	preLetter string // canonical "a", "b", or "rc"
	preNum    int
	hasPost   bool
	postNum   int
	hasDev    bool
	devNum    int
	hasLocal  bool
	local     string
}

var (
	pep440RE = regexp.MustCompile(
		`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)` +
			`([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?` +
			`((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?` +
			`([-_.]?dev[-_.]?\d*)?` +
			`(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)
	pepLetterRE = regexp.MustCompile(`[a-z]+`)
	pepDigitsRE = regexp.MustCompile(`\d+`)
)

// parsePEP440 parses a PEP 440 version string (case-insensitive, packaging
// normalizes via lower-casing before matching).
func parsePEP440(s string) (Version, bool) {
	v := Version{}
	t := strings.ToLower(strings.TrimSpace(s))
	m := pep440RE.FindStringSubmatch(t)
	if m == nil {
		return v, false
	}
	if m[1] != "" {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return v, false
		}
		v.epoch = n
	}
	for _, part := range strings.Split(m[2], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return v, false
		}
		v.release = append(v.release, n)
	}
	if m[3] != "" {
		v.hasPre = true
		letter := pepLetterRE.FindString(m[3])
		v.preLetter = pepNormalizePreLetter(letter)
		v.preNum = pepDigitsOrZero(m[3])
	}
	if m[4] != "" {
		v.hasPost = true
		v.postNum = pepDigitsOrZero(m[4])
	}
	if m[5] != "" {
		v.hasDev = true
		v.devNum = pepDigitsOrZero(m[5])
	}
	if m[6] != "" {
		v.hasLocal = true
		v.local = m[6]
	}
	return v, true
}

func pepNormalizePreLetter(letter string) string {
	switch letter {
	case "a", "alpha":
		return "a"
	case "b", "beta":
		return "b"
	default: // c, rc, pre, preview
		return "rc"
	}
}

func pepDigitsOrZero(s string) int {
	d := pepDigitsRE.FindString(s)
	if d == "" {
		return 0
	}
	n, _ := strconv.Atoi(d)
	return n
}

// isPrerelease mirrors Version.is_prerelease.
func (v Version) isPrerelease() bool { return v.hasPre || v.hasDev }

// isPostrelease mirrors Version.is_postrelease.
func (v Version) isPostrelease() bool { return v.hasPost }

// withoutLocal returns a copy of v with the local segment stripped
// (Version(v.public)).
func (v Version) withoutLocal() Version {
	v.hasLocal = false
	v.local = ""
	return v
}

// String mirrors packaging.version.Version.__str__ (the canonical form).
func (v Version) String() string { return canonicalizeVersion(v, false) }

// ---------------------------------------------------------------------------
// Version comparison (port of packaging.version._cmpkey ordering)
// ---------------------------------------------------------------------------

func compareVersions(a, b Version) int {
	if c := cmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	if c := compareRelease(a.release, b.release); c != 0 {
		return c
	}
	// pre: NegativeInfinity (dev-only) < real pre < Infinity (no pre)
	if c := cmpInt(preTier(a), preTier(b)); c != 0 {
		return c
	}
	if preTier(a) == 0 { // both real prereleases
		if c := strings.Compare(a.preLetter, b.preLetter); c != 0 {
			return c
		}
		if c := cmpInt(a.preNum, b.preNum); c != 0 {
			return c
		}
	}
	// post: NegativeInfinity (no post) < real post
	pa, pb := -1, -1
	if a.hasPost {
		pa = a.postNum
	}
	if b.hasPost {
		pb = b.postNum
	}
	if c := cmpInt(pa, pb); c != 0 {
		return c
	}
	// dev: Infinity (no dev) > real dev
	da, db := int(^uint(0)>>1), int(^uint(0)>>1)
	if a.hasDev {
		da = a.devNum
	}
	if b.hasDev {
		db = b.devNum
	}
	if c := cmpInt(da, db); c != 0 {
		return c
	}
	return compareLocal(a, b)
}

// preTier returns -1 for a dev-only release (NegativeInfinity), 0 for a real
// prerelease, and 1 for "no prerelease" (Infinity).
func preTier(v Version) int {
	if !v.hasPre && !v.hasPost && v.hasDev {
		return -1
	}
	if !v.hasPre {
		return 1
	}
	return 0
}

func compareRelease(a, b []int) int {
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
		if c := cmpInt(va, vb); c != 0 {
			return c
		}
	}
	return 0
}

func stripTrailingZeros(r []int) []int {
	i := len(r)
	for i > 0 && r[i-1] == 0 {
		i--
	}
	return r[:i]
}

// compareLocal is the simplified local-segment comparison (see divergence note).
func compareLocal(a, b Version) int {
	if a.hasLocal == b.hasLocal && a.local == b.local {
		return 0
	}
	if !a.hasLocal {
		return -1
	}
	if !b.hasLocal {
		return 1
	}
	return strings.Compare(a.local, b.local)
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

// baseEqual reports whether two versions share the same base version (epoch +
// release), mirroring Version(a.base_version) == Version(b.base_version).
func baseEqual(a, b Version) bool {
	return a.epoch == b.epoch && compareRelease(a.release, b.release) == 0
}

// ---------------------------------------------------------------------------
// Canonicalization + version splitting (packaging.utils / specifiers helpers)
// ---------------------------------------------------------------------------

var trailingZeroRE = regexp.MustCompile(`(\.0)+$`)

// canonicalizeVersion ports packaging.utils.canonicalize_version for an
// already-parsed Version.
func canonicalizeVersion(v Version, stripTrailingZero bool) string {
	var parts strings.Builder
	if v.epoch != 0 {
		fmt.Fprintf(&parts, "%d!", v.epoch)
	}
	segs := make([]string, len(v.release))
	for i, r := range v.release {
		segs[i] = strconv.Itoa(r)
	}
	releaseSegment := strings.Join(segs, ".")
	if stripTrailingZero {
		releaseSegment = trailingZeroRE.ReplaceAllString(releaseSegment, "")
	}
	parts.WriteString(releaseSegment)
	if v.hasPre {
		parts.WriteString(v.preLetter + strconv.Itoa(v.preNum))
	}
	if v.hasPost {
		fmt.Fprintf(&parts, ".post%d", v.postNum)
	}
	if v.hasDev {
		fmt.Fprintf(&parts, ".dev%d", v.devNum)
	}
	if v.hasLocal {
		parts.WriteString("+" + v.local)
	}
	return parts.String()
}

var prefixRE = regexp.MustCompile(`^([0-9]+)((?:a|b|c|rc)[0-9]+)$`)

// versionSplit ports packaging.specifiers._version_split.
func versionSplit(version string) []string {
	var result []string
	epoch := "0"
	rest := version
	if i := strings.LastIndex(version, "!"); i >= 0 {
		if version[:i] != "" {
			epoch = version[:i]
		}
		rest = version[i+1:]
	}
	result = append(result, epoch)
	for _, item := range strings.Split(rest, ".") {
		if m := prefixRE.FindStringSubmatch(item); m != nil {
			result = append(result, m[1], m[2])
		} else {
			result = append(result, item)
		}
	}
	return result
}

// versionJoin ports packaging.specifiers._version_join.
func versionJoin(components []string) string {
	if len(components) == 0 {
		return "!"
	}
	return components[0] + "!" + strings.Join(components[1:], ".")
}

// isNotSuffix ports packaging.specifiers._is_not_suffix.
func isNotSuffix(segment string) bool {
	for _, prefix := range []string{"dev", "a", "b", "c", "rc", "post"} {
		if strings.HasPrefix(segment, prefix) {
			return false
		}
	}
	return true
}

// padVersion ports packaging.specifiers._pad_version (only the left result is
// used by callers, but both are returned for fidelity).
func padVersion(left, right []string) ([]string, []string) {
	li := 0
	for li < len(left) && isAllDigits(left[li]) {
		li++
	}
	ri := 0
	for ri < len(right) && isAllDigits(right[ri]) {
		ri++
	}
	leftLead, leftRest := left[:li], left[li:]
	rightLead, rightRest := right[:ri], right[ri:]

	leftPad := len(rightLead) - len(leftLead)
	rightPad := len(leftLead) - len(rightLead)

	outLeft := append([]string{}, leftLead...)
	for i := 0; i < leftPad; i++ {
		outLeft = append(outLeft, "0")
	}
	outLeft = append(outLeft, leftRest...)

	outRight := append([]string{}, rightLead...)
	for i := 0; i < rightPad; i++ {
		outRight = append(outRight, "0")
	}
	outRight = append(outRight, rightRest...)

	return outLeft, outRight
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// SpecifierSet (port of packaging.specifiers.SpecifierSet)
// ---------------------------------------------------------------------------

// SpecifierSet is a parsed set of version specifiers.
type SpecifierSet struct {
	specs []specifier
}

type specifier struct {
	operator string
	version  string  // raw (normalized) version text, incl. any trailing ".*"
	parsed   Version // parsed version; not valid for "===" or wildcard specs
	hasWild  bool    // version ends with ".*"
}

var specifierRE = regexp.MustCompile(`^\s*(===|==|~=|!=|<=|>=|<|>)\s*(.+?)\s*$`)

// parseSpecifierSet parses a normalized constraint string. On failure it returns
// the offending clause (repr) for the error message.
func parseSpecifierSet(normalized string) (SpecifierSet, string, bool) {
	var set SpecifierSet
	for _, raw := range strings.Split(normalized, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		m := specifierRE.FindStringSubmatch(raw)
		if m == nil {
			return SpecifierSet{}, strings.TrimSpace(raw), false
		}
		op, ver := m[1], m[2]
		s := specifier{operator: op, version: ver}
		if op == "===" {
			// Arbitrary equality: any string is accepted verbatim.
			set.specs = append(set.specs, s)
			continue
		}
		if (op == "==" || op == "!=") && strings.HasSuffix(ver, ".*") {
			// Prefix-match wildcard. The prefix must be a parseable version.
			if _, ok := parsePEP440(ver[:len(ver)-2]); !ok {
				return SpecifierSet{}, strings.TrimSpace(raw), false
			}
			s.hasWild = true
			set.specs = append(set.specs, s)
			continue
		}
		parsed, ok := parsePEP440(ver)
		if !ok {
			return SpecifierSet{}, strings.TrimSpace(raw), false
		}
		if op == "~=" && len(parsed.release) < 2 {
			// Compatible release requires at least two release segments.
			return SpecifierSet{}, strings.TrimSpace(raw), false
		}
		s.parsed = parsed
		set.specs = append(set.specs, s)
	}
	return set, "", true
}

// Contains ports SpecifierSet.contains(item, prereleases=True): true when item
// satisfies every specifier. An empty set contains everything.
func (set SpecifierSet) Contains(item Version) bool {
	for _, s := range set.specs {
		if !s.contains(item) {
			return false
		}
	}
	return true
}

// contains dispatches to the operator comparison (prereleases always allowed).
func (s specifier) contains(prospective Version) bool {
	switch s.operator {
	case "~=":
		return compareCompatible(prospective, s.parsed)
	case "==":
		return compareEqual(prospective, s)
	case "!=":
		return !compareEqual(prospective, s)
	case "<=":
		return compareLessThanEqual(prospective, s.parsed)
	case ">=":
		return compareGreaterThanEqual(prospective, s.parsed)
	case "<":
		return compareLessThan(prospective, s.parsed)
	case ">":
		return compareGreaterThan(prospective, s.parsed)
	case "===":
		return strings.EqualFold(prospective.String(), s.version)
	}
	return false
}

func compareLessThanEqual(prospective, spec Version) bool {
	return compareVersions(prospective.withoutLocal(), spec) <= 0
}

func compareGreaterThanEqual(prospective, spec Version) bool {
	return compareVersions(prospective.withoutLocal(), spec) >= 0
}

func compareLessThan(prospective, spec Version) bool {
	if compareVersions(prospective, spec) >= 0 {
		return false
	}
	if !spec.isPrerelease() && prospective.isPrerelease() {
		if baseEqual(prospective, spec) {
			return false
		}
	}
	return true
}

func compareGreaterThan(prospective, spec Version) bool {
	if compareVersions(prospective, spec) <= 0 {
		return false
	}
	if !spec.isPostrelease() && prospective.isPostrelease() {
		if baseEqual(prospective, spec) {
			return false
		}
	}
	if prospective.hasLocal {
		if baseEqual(prospective, spec) {
			return false
		}
	}
	return true
}

// compareEqual ports Specifier._compare_equal (supports the ".*" wildcard).
func compareEqual(prospective Version, s specifier) bool {
	if s.hasWild {
		specPrefix, _ := parsePEP440(s.version[:len(s.version)-2])
		normalizedProspective := canonicalizeVersion(prospective.withoutLocal(), false)
		normalizedSpec := canonicalizeVersion(specPrefix, false)
		splitSpec := versionSplit(normalizedSpec)
		splitProspective := versionSplit(normalizedProspective)
		paddedProspective, _ := padVersion(splitProspective, splitSpec)
		if len(paddedProspective) < len(splitSpec) {
			return false
		}
		shortened := paddedProspective[:len(splitSpec)]
		return equalStringSlices(shortened, splitSpec)
	}
	specVersion := s.parsed
	p := prospective
	if !specVersion.hasLocal {
		p = prospective.withoutLocal()
	}
	return compareVersions(p, specVersion) == 0
}

// compareCompatible ports Specifier._compare_compatible ("~=").
func compareCompatible(prospective, spec Version) bool {
	specStr := canonicalizeVersion(spec, false)
	split := versionSplit(specStr)
	var kept []string
	for _, seg := range split {
		if !isNotSuffix(seg) {
			break
		}
		kept = append(kept, seg)
	}
	if len(kept) > 0 {
		kept = kept[:len(kept)-1]
	}
	prefix := versionJoin(kept) + ".*"
	if !compareGreaterThanEqual(prospective, spec) {
		return false
	}
	return compareEqual(prospective, specifier{operator: "==", version: prefix, hasWild: true})
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
