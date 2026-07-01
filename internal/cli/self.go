package cli

// Version checking and self-update commands. Faithful port of the `self` Typer
// group from src/specify_cli/_version.py.
//
// `self check` is a byte-exact port of the Python command: it fetches the latest
// GitHub release tag, compares it against the compiled-in version using PEP 440
// ordering, and prints the same status / manual-fallback messages.
//
// `self upgrade` ports the faithful resolution logic (--tag validation, latest
// release fetch, target-tag-unparseable handling, and the "already on latest"
// comparison) but ADAPTS the upgrade mechanism. The Python CLI upgrades a
// pip/uv/pipx install by shelling out to an installer; a single compiled Go
// binary cannot replace itself that way, so where Python would run the installer
// this port detects the install method (go install / Homebrew / manual) and
// prints install-specific guidance. This deviation is intentional — see the
// command help and the porting notes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/authentication"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
)

const (
	githubAPILatest = "https://api.github.com/repos/github/spec-kit/releases/latest"

	resolutionFailureOffline     = "offline or timeout"
	resolutionFailureRateLimited = "rate limited (configure ~/.specify/auth.json with a GitHub token)"
	resolutionFailureHTTPPrefix  = "HTTP "

	githubSourceURL      = "git+https://github.com/github/spec-kit.git"
	manualTagPlaceholder = "vX.Y.Z"

	invalidTagMessage = "Invalid --tag: expected vMAJOR.MINOR.PATCH[suffix]"

	unknownVersion = "unknown"
)

// _PRERELEASE_TAG_PATTERN
var prereleaseTagPattern = regexp.MustCompile(`(?i)^([0-9]+\.[0-9]+\.[0-9]+)[-.]?(alpha|beta|a|b|rc)[-.]?([0-9]+)(.*)$`)

// _TAG_REGEX (case-sensitive)
var tagRegex = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:(?:\.?dev[0-9]+)|(?:[-.]?(?:a|b|rc|alpha|beta)[-.]?[0-9]+))?(?:\+[A-Za-z0-9]+(?:\.[A-Za-z0-9]+)*)?$`)

// newSelfCmd builds the `self` command group. Ports self_app in _version.py.
func newSelfCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "self",
		Short: "Manage the specify CLI itself: check for newer releases, preview upgrades with --dry-run, and upgrade in place.",
	}
	cmd.AddCommand(newSelfCheckCmd())
	cmd.AddCommand(newSelfUpgradeCmd())
	return cmd
}

// ---------------------------------------------------------------------------
// self check
// ---------------------------------------------------------------------------

func newSelfCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Check whether a newer specify-cli release is available. Read-only.",
		Long: "Check whether a newer specify-cli release is available. Read-only.\n\n" +
			"This command only checks for updates; it does not modify your installation.\n" +
			"Use `specify self upgrade` to actually perform the upgrade once you've seen\n" +
			"the result here, or `specify self upgrade --dry-run` to preview the\n" +
			"installer command without running it.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSelfCheck()
		},
	}
}

func runSelfCheck() error {
	installed := getInstalledVersion()
	tag, failure, err := fetchLatestReleaseTag()
	if err != nil {
		// Malformed GitHub response: in Python this ValueError propagates and
		// exits 1 with a traceback; here it surfaces as an error → exit 1.
		return err
	}

	if tag == "" {
		// Graceful-failure path (FR-008). failure is one of the enumerated
		// strings from fetchLatestReleaseTag() — never a URL/body/traceback.
		console.Print("Installed: " + installed)
		console.Print("[yellow]Could not check latest release:[/yellow] " + failure)
		return nil
	}

	manualTag, manualOK := manualTagOrPlaceholder(tag)
	latestDisplay := manualTagPlaceholder
	if manualOK {
		latestDisplay = manualTag
	}

	if !manualOK {
		if installed == unknownVersion {
			console.Print("Current version could not be determined.")
			console.Print("Latest release: " + latestDisplay)
		} else {
			console.Print("Installed: " + installed)
			console.Print("Latest release: " + latestDisplay)
		}
		console.Print("[yellow]Could not validate latest release tag from GitHub.[/yellow]")
		console.Print("\nManual fallback:")
		console.Print("  uv tool install specify-cli --force --from " + manualSourceSpec(""))
		console.Print("  pipx install --force " + manualSourceSpec(""))
		return nil
	}

	if installed == unknownVersion {
		// FR-020: surface the latest release and the recovery action even when
		// the local distribution metadata is unavailable.
		console.Print("Current version could not be determined.")
		console.Print("Latest release: " + latestDisplay)
		console.Print("\nManual fallback:")
		console.Print("  uv tool install specify-cli --force --from " + manualSourceSpec(manualTag))
		console.Print("  pipx install --force " + manualSourceSpec(manualTag))
		console.Print("\nIf this install can still be detected:")
		console.Print("  specify self upgrade")
		return nil
	}

	latestNormalized := normalizeTag(manualTag)
	if isNewer(latestNormalized, installed) {
		console.Print("[green]Update available:[/green] " + installed + " → " + latestDisplay)
		console.Print("\nTo upgrade:")
		console.Print("  specify self upgrade")
		console.Print("\nManual fallback:")
		console.Print("  uv tool install specify-cli --force --from " + manualSourceSpec(manualTag))
		console.Print("  pipx install --force " + manualSourceSpec(manualTag))
		return nil
	}

	// Reached only when manualTag parsed cleanly and installed is parseable AND
	// >= latest → "up to date" (FR-006).
	console.Print("[green]Up to date:[/green] " + installed)
	return nil
}

// ---------------------------------------------------------------------------
// self upgrade
// ---------------------------------------------------------------------------

func newSelfUpgradeCmd() *cobra.Command {
	var dryRun bool
	var tag string

	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade specify-cli to the latest release (or a pinned --tag).",
		Long: "Upgrade specify-cli to the latest release (or a pinned --tag).\n\n" +
			"Use --dry-run to preview without mutating anything. See `specify self check`\n" +
			"for the non-destructive read-only counterpart.\n\n" +
			"Note: this Go port is a single compiled binary and cannot replace itself in\n" +
			"place the way the Python CLI upgrades a pip/uv/pipx install. It resolves the\n" +
			"target release and prints install-method-specific guidance instead of running\n" +
			"an installer subprocess.",
		RunE: func(cmd *cobra.Command, args []string) error {
			hasTag := cmd.Flags().Changed("tag")
			return runSelfUpgrade(dryRun, hasTag, tag)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false,
		"Print the preview (method, current, target, installer argv) and exit 0 without launching the installer subprocess.")
	cmd.Flags().StringVar(&tag, "tag", "",
		"Pin the target version (vX.Y.Z[suffix]). Without --tag, the latest stable release is resolved via GitHub Releases.")
	return cmd
}

func runSelfUpgrade(dryRun, hasTag bool, tagValue string) error {
	// --tag validation (regex + PEP 440). Bad values print the message and exit 1.
	var pinnedTag string
	if hasTag {
		validated, ok := validateTag(tagValue)
		if !ok {
			console.Print(invalidTagMessage)
			return errExit(1)
		}
		pinnedTag = validated
	}

	// Resolve the target tag. A pinned --tag skips network resolution.
	var targetTag string
	if hasTag {
		targetTag = pinnedTag
	} else {
		fetched, failure, err := fetchLatestReleaseTag()
		if err != nil {
			return err
		}
		if fetched == "" {
			// Resolver could not produce a tag → categorized failure, exit 1
			// (action-oriented, unlike `self check` which exits 0).
			console.Print("Upgrade aborted: " + failure)
			return errExit(1)
		}
		validated, ok := validateTag(fetched)
		if !ok {
			console.Print("Upgrade aborted: resolved release tag is not a comparable version.")
			console.Print("Try again later or pin a stable release with --tag vX.Y.Z.")
			return errExit(1)
		}
		targetTag = validated
	}

	current := getInstalledVersion()
	method := detectInstallMethod()

	// --dry-run preview path: shows what would happen and exits 0 without acting.
	if dryRun {
		console.Print("Dry run — no changes will be made.")
		console.Print("Detected install method: " + methodLabel(method))
		console.Print("Current version: " + current)
		console.Print("Target version: " + targetTag)
		console.Print("Command that would be executed: " + installCommand(method, targetTag))
		return nil
	}

	targetVer, tok := parseVersionText(targetTag)
	if !tok {
		// Defensive: validateTag() already rejects bad targets before this point.
		console.Print("Upgrade aborted: resolved release tag is not a comparable version.")
		console.Print("Try again later or pin a stable release with --tag vX.Y.Z.")
		return errExit(1)
	}

	var curVer pepVersion
	curOK := false
	if current != unknownVersion {
		curVer, curOK = parseVersionText(current)
		// Unpinned: a target that is not strictly newer is a no-op.
		if !hasTag && curOK && !(pepCompare(targetVer, curVer) > 0) {
			if pepCompare(targetVer, curVer) == 0 {
				console.Print("Already on latest release: " + targetTag)
			} else {
				console.Print("Already on latest release or newer: " + current)
			}
			return nil
		}
		// Pinned: no-op only on an exact parseable match.
		if hasTag && curOK && pepCompare(targetVer, curVer) == 0 {
			console.Print("Already on requested release: " + targetTag)
			return nil
		}
	}

	// A pinned target older than the installed version is a downgrade — say so.
	verb := "Upgrading"
	if hasTag && curOK && pepCompare(targetVer, curVer) < 0 {
		verb = "Downgrading"
	}
	console.Print(fmt.Sprintf("%s specify-cli %s → %s.", verb, current, targetTag))

	// DEVIATION: the Python CLI would launch an installer subprocess here. A
	// compiled Go binary cannot replace itself in place, so emit install-method
	// guidance instead of fabricating a pip/uv upgrade.
	emitUpgradeGuidance(method, targetTag)
	return nil
}

// ---------------------------------------------------------------------------
// Install-method detection (Go-adapted) and guidance
// ---------------------------------------------------------------------------

type installMethod int

const (
	installGoInstall installMethod = iota
	installHomebrew
	installManual
)

// detectInstallMethod classifies how this binary was installed using the
// executable path. This is the Go-appropriate analog of _detect_install_method
// (which probes uv/pipx/editable installs); the outcomes are go install /
// Homebrew / manual download.
func detectInstallMethod() installMethod {
	exe, err := os.Executable()
	if err != nil {
		return installManual
	}
	resolved := exe
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		resolved = r
	}
	if strings.Contains(resolved, "/Cellar/") || strings.Contains(resolved, "/homebrew/") {
		return installHomebrew
	}
	dir := filepath.Clean(filepath.Dir(resolved))
	if gobin := os.Getenv("GOBIN"); gobin != "" && filepath.Clean(gobin) == dir {
		return installGoInstall
	}
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			gopath = filepath.Join(home, "go")
		}
	}
	if gopath != "" {
		for _, entry := range filepath.SplitList(gopath) {
			if entry != "" && filepath.Clean(filepath.Join(entry, "bin")) == dir {
				return installGoInstall
			}
		}
	}
	return installManual
}

func methodLabel(m installMethod) string {
	switch m {
	case installGoInstall:
		return "go install"
	case installHomebrew:
		return "Homebrew"
	default:
		return "manual download"
	}
}

func installCommand(m installMethod, targetTag string) string {
	switch m {
	case installGoInstall:
		return "go install github.com/sorins/go-speckit/cmd/specify@" + targetTag
	case installHomebrew:
		return "brew upgrade specify"
	default:
		return "download from https://github.com/github/spec-kit/releases"
	}
}

// emitUpgradeGuidance prints install-method-specific upgrade instructions. This
// replaces the Python installer subprocess (see the DEVIATION note above).
func emitUpgradeGuidance(m installMethod, targetTag string) {
	console.Print("This build of specify is a compiled Go binary and cannot upgrade itself in place")
	console.Print("(the Python CLI upgrades a pip/uv/pipx install; this Go port cannot).")
	switch m {
	case installGoInstall:
		console.Print("Detected install method: go install. Reinstall the target release with:")
		console.Print("  " + installCommand(m, targetTag))
	case installHomebrew:
		console.Print("Detected install method: Homebrew. Upgrade with:")
		console.Print("  " + installCommand(m, targetTag))
	default:
		console.Print("Could not identify your install method automatically.")
		console.Print("Download the latest release from:")
		console.Print("  https://github.com/github/spec-kit/releases")
	}
}

// ---------------------------------------------------------------------------
// Version helpers (faithful ports of the pure functions in _version.py)
// ---------------------------------------------------------------------------

// getInstalledVersion ports _get_installed_version. The Python function reads the
// installed pip/uv distribution and can return "unknown"; a compiled Go binary
// always knows its version, so this returns the compiled-in value (the unknown
// branches above are ported faithfully but unreachable here).
func getInstalledVersion() string {
	return version.Get()
}

// normalizeTag ports _normalize_tag.
func normalizeTag(tag string) string {
	normalized := tag
	if strings.HasPrefix(normalized, "v") {
		normalized = normalized[1:]
	}
	m := prereleaseTagPattern.FindStringSubmatch(normalized)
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

// isNewer ports _is_newer. It does NOT re-normalize (matching Python).
func isNewer(latest, current string) bool {
	if latest == unknownVersion || current == unknownVersion {
		return false
	}
	lv, ok1 := pepParse(latest)
	cv, ok2 := pepParse(current)
	if !ok1 || !ok2 {
		return false
	}
	return pepCompare(lv, cv) > 0
}

// parseVersionText ports _parse_version_text: normalize, then parse.
func parseVersionText(value string) (pepVersion, bool) {
	return pepParse(normalizeTag(value))
}

// validateTag ports _validate_tag. ok=false corresponds to typer.BadParameter;
// the single message for every failure mode is invalidTagMessage.
func validateTag(tag string) (string, bool) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "", false
	}
	if strings.HasPrefix(tag, "V") {
		tag = "v" + tag[1:]
	}
	if !tagRegex.MatchString(tag) {
		return "", false
	}
	if _, ok := pepParse(normalizeTag(tag)); !ok {
		return "", false
	}
	return tag, true
}

// manualTagOrPlaceholder ports _manual_tag_or_placeholder. ok=false means the tag
// failed validation (Python returns None).
func manualTagOrPlaceholder(tag string) (string, bool) {
	return validateTag(tag)
}

// manualSourceSpec ports _manual_source_spec. An empty targetTag yields the
// vX.Y.Z placeholder.
func manualSourceSpec(targetTag string) string {
	t := targetTag
	if t == "" {
		t = manualTagPlaceholder
	}
	return githubSourceURL + "@" + t
}

// fetchLatestReleaseTag ports _fetch_latest_release_tag. On success returns
// (tag, "", nil); on a documented network/HTTP failure returns ("", category,
// nil); on a malformed body returns ("", "", err) so the caller can propagate it.
func fetchLatestReleaseTag() (string, string, error) {
	resp, err := authentication.OpenURL(
		githubAPILatest, 5,
		map[string]string{"Accept": "application/vnd.github+json"},
		nil,
	)
	if err != nil {
		var he *authentication.HTTPError
		if errors.As(err, &he) {
			// Order matters: 403 (primary rate limit) and 429 (secondary) both
			// get the actionable token hint; other statuses surface as "HTTP N".
			if he.Code == 403 || he.Code == 429 {
				return "", resolutionFailureRateLimited, nil
			}
			return "", fmt.Sprintf("%s%d", resolutionFailureHTTPPrefix, he.Code), nil
		}
		// URLError / OSError equivalent → offline.
		return "", resolutionFailureOffline, nil
	}
	defer resp.Close()

	body, err := io.ReadAll(resp)
	if err != nil {
		return "", resolutionFailureOffline, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		// json.loads would raise here; no catch-all → propagate.
		return "", "", err
	}
	tag, _ := payload["tag_name"].(string)
	if tag == "" {
		return "", "", errors.New("GitHub API response missing valid tag_name")
	}
	return tag, "", nil
}

// ---------------------------------------------------------------------------
// PEP 440 version parse + compare (subset), adapted from internal/util/version.go.
// Duplicated here (not imported) because those helpers are unexported and this
// package must not edit the util package.
// ---------------------------------------------------------------------------

type pepVersion struct {
	epoch   int
	release []int
	preL    int // prerelease tier: -1 none, 0 a, 1 b, 2 rc
	preN    int
	hasPost bool
	post    int
	hasDev  bool
	dev     int
	local   string
}

var pepVersionRE = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)([-_.]?(?:a|b|c|rc|alpha|beta|pre|preview)[-_.]?\d*)?((?:-\d+)|(?:[-_.]?(?:post|rev|r)[-_.]?\d*))?([-_.]?dev[-_.]?\d*)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

var pepPreLetterRE = regexp.MustCompile(`[-_.]?([a-z]+)[-_.]?(\d*)`)

var pepDigitsRE = regexp.MustCompile(`\d+`)

func pepParse(s string) (pepVersion, bool) {
	v := pepVersion{preL: -1}
	t := strings.ToLower(strings.TrimSpace(s))
	m := pepVersionRE.FindStringSubmatch(t)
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
		sm := pepPreLetterRE.FindStringSubmatch(m[3])
		if sm != nil {
			v.preL = pepNormalizePreLetter(sm[1])
			v.preN = pepDigitsOrZero(sm[2])
		}
	}
	if m[4] != "" {
		v.hasPost = true
		v.post = pepDigitsOrZero(m[4])
	}
	if m[5] != "" {
		v.hasDev = true
		v.dev = pepDigitsOrZero(m[5])
	}
	if m[6] != "" {
		v.local = m[6]
	}
	return v, true
}

func pepNormalizePreLetter(letter string) int {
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

func pepDigitsOrZero(s string) int {
	d := pepDigitsRE.FindString(s)
	if d == "" {
		return 0
	}
	n, _ := strconv.Atoi(d)
	return n
}

func pepStripTrailingZeros(r []int) []int {
	i := len(r)
	for i > 0 && r[i-1] == 0 {
		i--
	}
	return r[:i]
}

func pepCompareReleases(a, b []int) int {
	ra := pepStripTrailingZeros(a)
	rb := pepStripTrailingZeros(b)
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

func pepCmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// pepCompare implements the full PEP 440 ordering (the packaging _cmpkey).
func pepCompare(a, b pepVersion) int {
	if c := pepCmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	if c := pepCompareReleases(a.release, b.release); c != 0 {
		return c
	}
	if c := pepCmpInt(pepPreTier(a), pepPreTier(b)); c != 0 {
		return c
	}
	if pepPreTier(a) == 0 { // both have a real prerelease
		if c := pepCmpInt(a.preL, b.preL); c != 0 {
			return c
		}
		if c := pepCmpInt(a.preN, b.preN); c != 0 {
			return c
		}
	}
	pa, pb := -1, -1
	if a.hasPost {
		pa = a.post
	}
	if b.hasPost {
		pb = b.post
	}
	if c := pepCmpInt(pa, pb); c != 0 {
		return c
	}
	da, db := math.MaxInt, math.MaxInt
	if a.hasDev {
		da = a.dev
	}
	if b.hasDev {
		db = b.dev
	}
	if c := pepCmpInt(da, db); c != 0 {
		return c
	}
	return pepCompareLocal(a.local, b.local)
}

// pepPreTier returns -1 for a dev-only release (NegativeInfinity), 0 for a real
// prerelease, and 1 for "no prerelease" (Infinity).
func pepPreTier(v pepVersion) int {
	if v.preL < 0 && !v.hasPost && v.hasDev {
		return -1
	}
	if v.preL < 0 {
		return 1
	}
	return 0
}

func pepCompareLocal(a, b string) int {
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
