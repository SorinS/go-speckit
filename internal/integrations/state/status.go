// This file ports src/specify_cli/integration_status.py: read-only status
// reporting for project integration state. It backs the `integration status`
// command, reading .specify/integration.json plus per-integration manifests,
// detecting installed/unknown agents, multi-install safety, and managed-file
// drift, and returns a machine-readable report.
//
// The Python INTEGRATION_REGISTRY is the concrete integration registry; here the
// equivalent registry lives in internal/agents (Registry/Get + the
// MultiInstallSafe metadata flag), so status needs only that package plus the
// manifest reader — not internal/integrations — which also keeps the import
// graph acyclic.
//
// Ordering note: the Python IntegrationManifest.files dict is insertion-ordered,
// but the Go manifest exposes only an unordered Files() map. To keep report
// output deterministic, per-manifest file iteration here is sorted by relative
// path; this is a deliberate, output-only deviation from Python's insertion
// order.
package intstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

var manifestKeyRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var windowsReservedManifestBasenames = func() map[string]struct{} {
	m := map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	}
	for i := 1; i < 10; i++ {
		m[fmt.Sprintf("COM%d", i)] = struct{}{}
		m[fmt.Sprintf("LPT%d", i)] = struct{}{}
	}
	return m
}()

const sharedManifestKey = "speckit"

// Finding ports the dict[str, str] produced by _finding. Optional keys are
// omitted when empty, mirroring Python's conditional insertion and preserving
// the severity/code/message/integration/path/suggestion field order.
type Finding struct {
	Severity    string `json:"severity"`
	Code        string `json:"code"`
	Message     string `json:"message"`
	Integration string `json:"integration,omitempty"`
	Path        string `json:"path,omitempty"`
	Suggestion  string `json:"suggestion,omitempty"`
}

// ManifestSummary ports the dict produced by _manifest_summary.
type ManifestSummary struct {
	Manifest      string   `json:"manifest"`
	Readable      bool     `json:"readable"`
	TrackedFiles  int      `json:"tracked_files"`
	MissingFiles  []string `json:"missing_files"`
	ModifiedFiles []string `json:"modified_files"`
	InvalidFiles  []string `json:"invalid_files"`
}

// OrderedManifests preserves manifest insertion order for JSON output, matching
// the Python dict keyed by integration key.
type OrderedManifests struct {
	keys    []string
	entries map[string]ManifestSummary
}

func newOrderedManifests() *OrderedManifests {
	return &OrderedManifests{entries: map[string]ManifestSummary{}}
}

func (o *OrderedManifests) set(key string, summary ManifestSummary) {
	if _, ok := o.entries[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.entries[key] = summary
}

func (o *OrderedManifests) values() []ManifestSummary {
	out := make([]ManifestSummary, 0, len(o.keys))
	for _, k := range o.keys {
		out = append(out, o.entries[k])
	}
	return out
}

// MarshalJSON emits the manifests object in insertion order.
func (o *OrderedManifests) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		vb, err := json.Marshal(o.entries[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Report ports the dict returned by build_integration_status_report.
type Report struct {
	Status                         string            `json:"status"`
	DefaultIntegration             *string           `json:"default_integration"`
	InstalledIntegrations          []string          `json:"installed_integrations"`
	RecordedInstalledIntegrations  []string          `json:"recorded_installed_integrations"`
	ManifestCheckedIntegrations    []string          `json:"manifest_checked_integrations"`
	MultiInstallSafe               *bool             `json:"multi_install_safe"`
	SharedTemplatesTargetAlignment *string           `json:"shared_templates_target_alignment"`
	MissingManagedFiles            int               `json:"missing_managed_files"`
	ModifiedManagedFiles           int               `json:"modified_managed_files"`
	InvalidManifestPaths           int               `json:"invalid_manifest_paths"`
	UncheckedManifests             int               `json:"unchecked_manifests"`
	Manifests                      *OrderedManifests `json:"manifests"`
	Findings                       []Finding         `json:"findings"`
}

// _finding → newFinding.
func newFinding(severity, code, message string, integration, path, suggestion string) Finding {
	return Finding{
		Severity:    severity,
		Code:        code,
		Message:     message,
		Integration: integration,
		Path:        path,
		Suggestion:  suggestion,
	}
}

// _status → computeStatus.
func computeStatus(findings []Finding) string {
	for _, item := range findings {
		if item.Severity == "error" {
			return "error"
		}
	}
	if len(findings) > 0 {
		return "warning"
	}
	return "ok"
}

// _with_error_detail → withErrorDetail.
func withErrorDetail(message string, err *IntegrationReadError) string {
	if err.Detail != "" {
		return fmt.Sprintf("%s Detail: %s", message, err.Detail)
	}
	return message
}

// _integration_state_error_message → integrationStateErrorMessage.
func integrationStateErrorMessage(err *IntegrationReadError) string {
	switch err.Kind {
	case "decode":
		return withErrorDetail(
			fmt.Sprintf("%s contains invalid JSON or is not valid UTF-8.", INTEGRATION_JSON), err)
	case "os":
		return withErrorDetail(fmt.Sprintf("Could not read %s.", INTEGRATION_JSON), err)
	case "not_object":
		return fmt.Sprintf("%s must contain a JSON object, got %s.", INTEGRATION_JSON, err.Detail)
	case "schema_too_new":
		schema := 0
		if err.Schema != nil {
			schema = *err.Schema
		}
		return fmt.Sprintf(
			"%s uses integration state schema %d, which is newer than this CLI supports; supported schema: %d.",
			INTEGRATION_JSON, schema, INTEGRATION_STATE_SCHEMA)
	}
	return fmt.Sprintf("Could not inspect %s.", INTEGRATION_JSON)
}

// _sha256_file → sha256FilePath.
func sha256FilePath(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// _strip_extended_length_prefix → stripExtendedLengthPrefix. Drops the Windows
// \\?\ extended-length prefix for path comparison (a no-op on POSIX).
func stripExtendedLengthPrefix(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) {
		return `\\` + path[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(path, `\\?\`) {
		return path[len(`\\?\`):]
	}
	return path
}

// _is_within_project → isWithinProject.
func isWithinProject(projectRootResolved, candidate string) bool {
	_, ok := lexicalRel(
		stripExtendedLengthPrefix(candidate),
		stripExtendedLengthPrefix(projectRootResolved),
	)
	return ok
}

// _safe_manifest_file → safeManifestFile. Returns ("", false) when the relative
// path is unsafe or escapes the project root.
func safeManifestFile(projectRoot, projectRootResolved, rel string, projectRootIsResolved bool) (string, bool) {
	if filepath.IsAbs(rel) || hasDotDotPath(rel) {
		return "", false
	}
	candidate := filepath.Join(projectRoot, rel)
	parts := pathParts(rel)
	if !projectRootIsResolved {
		walk := projectRoot
		for _, part := range parts[:max0(len(parts)-1)] {
			walk = filepath.Join(walk, part)
			if _, err := os.Lstat(walk); err != nil {
				if os.IsNotExist(err) {
					// Path.is_symlink() returns False for a missing path.
					continue
				}
				return "", false
			}
			if isSymlinkPath(walk) {
				return "", false
			}
		}
	}
	var candidateParent string
	if projectRootIsResolved {
		candidateParent = resolveStrictFalse(filepath.Dir(candidate))
	} else {
		candidateParent = absPath(filepath.Dir(candidate))
	}
	if !isWithinProject(projectRootResolved, candidateParent) {
		return "", false
	}
	return candidate, true
}

// _tracked_symlink_manifest_status → trackedSymlinkManifestStatus.
func trackedSymlinkManifestStatus(path, projectRootResolved string, projectRootIsResolved bool) string {
	target, err := os.Readlink(path)
	if err != nil {
		return "modified"
	}
	var targetPath string
	if filepath.IsAbs(target) {
		targetPath = target
	} else {
		targetPath = filepath.Join(filepath.Dir(path), target)
	}
	var containedParent string
	if projectRootIsResolved {
		containedParent = resolveStrictFalse(filepath.Dir(targetPath))
	} else {
		containedParent = absPath(filepath.Dir(targetPath))
	}
	if !isWithinProject(projectRootResolved, containedParent) {
		return "invalid"
	}
	if _, err := os.Lstat(targetPath); err != nil {
		if os.IsNotExist(err) {
			return "missing"
		}
		return "modified"
	}
	return "modified"
}

// _resolve_project_root_for_status → resolveProjectRootForStatus.
func resolveProjectRootForStatus(projectRoot string, findings *[]Finding) (string, bool) {
	// Go's resolveStrictFalse does not error, so the resolved branch always
	// applies (matching Python's normal path). The warning branch is retained
	// for parity but is effectively unreachable here.
	return resolveStrictFalse(projectRoot), true
}

// _is_safe_manifest_key → isSafeManifestKey.
func isSafeManifestKey(key string) bool {
	switch key {
	case "", ".", "..":
		return false
	}
	if strings.HasSuffix(key, ".") {
		return false
	}
	if !manifestKeyRe.MatchString(key) {
		return false
	}
	first := key
	if idx := strings.Index(key, "."); idx >= 0 {
		first = key[:idx]
	}
	if _, reserved := windowsReservedManifestBasenames[strings.ToUpper(first)]; reserved {
		return false
	}
	if strings.Contains(key, "/") || strings.Contains(key, `\`) {
		return false
	}
	return !filepath.IsAbs(key) && filepath.Base(key) == key
}

// _manifest_file_status → manifestFileStatus.
func manifestFileStatus(mf *manifest.IntegrationManifest, projectRootResolved string, projectRootIsResolved bool) (missing, modified, invalid, valid []string) {
	files := mf.Files()
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels) // deterministic; see package doc ordering note.

	for _, rel := range rels {
		expectedHash := files[rel]
		path, ok := safeManifestFile(mf.ProjectRoot(), projectRootResolved, rel, projectRootIsResolved)
		if !ok {
			invalid = append(invalid, rel)
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				valid = append(valid, rel)
				missing = append(missing, rel)
				continue
			}
			valid = append(valid, rel)
			modified = append(modified, rel)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			symlinkStatus := trackedSymlinkManifestStatus(path, projectRootResolved, projectRootIsResolved)
			if symlinkStatus == "invalid" {
				invalid = append(invalid, rel)
				continue
			}
			valid = append(valid, rel)
			if symlinkStatus == "missing" {
				missing = append(missing, rel)
				continue
			}
			modified = append(modified, rel)
			continue
		}
		valid = append(valid, rel)
		if !info.Mode().IsRegular() {
			modified = append(modified, rel)
			continue
		}
		actual, err := sha256FilePath(path)
		if err != nil {
			modified = append(modified, rel)
			continue
		}
		if actual != expectedHash {
			modified = append(modified, rel)
		}
	}
	return missing, modified, invalid, valid
}

// _default_not_installed_from_raw_state → defaultNotInstalledFromRawState.
func defaultNotInstalledFromRawState(rawState map[string]any) *string {
	if !isList(rawState["installed_integrations"]) {
		return nil
	}
	rawDefault := DefaultIntegrationKey(rawState)
	rawInstalled := InstalledIntegrationKeys(rawState)
	if rawDefault != nil && !containsString(rawInstalled, *rawDefault) {
		return rawDefault
	}
	return nil
}

// _manifest_summary → manifestSummary.
func manifestSummary(manifestPath, projectRoot string, readable bool, trackedFiles int, missing, modified, invalid []string) ManifestSummary {
	rel, _ := lexicalRel(manifestPath, projectRoot)
	return ManifestSummary{
		Manifest:      filepath.ToSlash(rel),
		Readable:      readable,
		TrackedFiles:  trackedFiles,
		MissingFiles:  orEmpty(missing),
		ModifiedFiles: orEmpty(modified),
		InvalidFiles:  orEmpty(invalid),
	}
}

// _manifest_owner → manifestOwner.
func manifestOwner(key string) string {
	if key == sharedManifestKey {
		return "shared Spec Kit infrastructure"
	}
	return fmt.Sprintf("integration '%s'", key)
}

// _manifest_suggestion → manifestSuggestion.
func manifestSuggestion(key string, defaultKey *string) string {
	if key == sharedManifestKey {
		if defaultKey != nil && inRegistry(*defaultKey) {
			return fmt.Sprintf(
				"Run `specify integration upgrade %s` to regenerate shared managed files.", *defaultKey)
		}
		return "Run `specify init --here --force --integration <key>` to regenerate shared managed files."
	}
	if !inRegistry(key) {
		return fmt.Sprintf(
			"Upgrade Spec Kit, reinstall with a supported CLI version, or remove the stale integration entry from %s.",
			INTEGRATION_JSON)
	}
	return fmt.Sprintf("Run `specify integration upgrade %s` or reinstall the integration.", key)
}

// BuildIntegrationStatusReport ports build_integration_status_report: return a
// machine-readable integration status report for projectRoot.
func BuildIntegrationStatusReport(projectRoot string) *Report {
	findings := []Finding{}
	projectRootResolved, projectRootIsResolved := resolveProjectRootForStatus(projectRoot, &findings)

	state, rawState, readErr := TryReadIntegrationJSONWithRaw(projectRoot)
	if readErr != nil {
		findings = append(findings, newFinding(
			"error", "integration-state-unreadable",
			integrationStateErrorMessage(readErr),
			"", INTEGRATION_JSON,
			fmt.Sprintf("Fix or delete %s, then retry.", INTEGRATION_JSON)))
		return buildReport(nil, []string{}, findings, newOrderedManifests(), nil, []string{}, []string{})
	}

	if state == nil {
		findings = append(findings, newFinding(
			"error", "integration-state-missing",
			fmt.Sprintf("%s is missing.", INTEGRATION_JSON),
			"", INTEGRATION_JSON,
			"Run `specify integration install <key>` to install an integration."))
		return buildReport(nil, []string{}, findings, newOrderedManifests(), nil, []string{}, []string{})
	}

	// raw_state is guaranteed non-nil here (state != nil).
	rawDefaultKey := DefaultIntegrationKey(rawState)
	rawInstalledValue := rawState["installed_integrations"]
	rawInstalledIsList := isList(rawInstalledValue)
	rawInstalledKeys := []string{}
	if rawInstalledIsList {
		rawInstalledKeys = InstalledIntegrationKeys(rawState)
	}
	defaultKey := rawDefaultKey
	if defaultKey == nil {
		defaultKey = DefaultIntegrationKey(state)
	}
	installedKeys := InstalledIntegrationKeys(state)
	rawDefaultNotInstalled := defaultNotInstalledFromRawState(rawState)

	var checkInstalledKeys []string
	if rawInstalledIsList && rawDefaultNotInstalled != nil && len(rawInstalledKeys) > 0 {
		checkInstalledKeys = rawInstalledKeys
	} else {
		checkInstalledKeys = installedKeys
	}
	recordedInstalledKeys := rawInstalledKeys

	if _, present := rawState["installed_integrations"]; present && !rawInstalledIsList {
		findings = append(findings, newFinding(
			"warning", "installed-integrations-invalid",
			fmt.Sprintf("installed_integrations must be a list, got %s.", pyTypeName(rawInstalledValue)),
			"", INTEGRATION_JSON,
			fmt.Sprintf("Fix %s, then retry.", INTEGRATION_JSON)))
	}
	if len(installedKeys) == 0 {
		findings = append(findings, newFinding(
			"warning", "no-installed-integrations",
			"No installed integrations are recorded.",
			"", "",
			"Run `specify integration install <key>` to install one."))
	}

	if len(rawInstalledKeys) > 0 && rawDefaultKey == nil {
		defaultKey = nil
		findings = append(findings, newFinding(
			"error", "default-integration-missing",
			"No default integration is recorded.",
			"", "",
			"Run `specify integration use <key>` after choosing an installed integration."))
	}

	if rawDefaultNotInstalled != nil {
		findings = append(findings, newFinding(
			"error", "default-integration-not-installed",
			fmt.Sprintf("Default integration '%s' is not listed in installed_integrations.", *rawDefaultNotInstalled),
			*rawDefaultNotInstalled, "",
			"Run `specify integration use <key>` for an installed integration, or reinstall the default integration."))
	}

	knownInstalled := []string{}
	unknownInstalled := []string{}
	for _, key := range checkInstalledKeys {
		if inRegistry(key) {
			knownInstalled = append(knownInstalled, key)
			continue
		}
		unknownInstalled = append(unknownInstalled, key)
		findings = append(findings, newFinding(
			"error", "unknown-integration",
			fmt.Sprintf("Integration '%s' is installed but is not known to this CLI.", key),
			key, "",
			fmt.Sprintf(
				"Upgrade Spec Kit, reinstall with a supported CLI version, or remove the stale integration entry from %s.",
				INTEGRATION_JSON)))
	}

	unsafe := []string{}
	for _, key := range knownInstalled {
		if !multiInstallSafeKey(key) {
			unsafe = append(unsafe, key)
		}
	}
	if len(checkInstalledKeys) > 1 {
		unsafe = append(unsafe, unknownInstalled...)
	}

	if len(checkInstalledKeys) > 1 && len(unsafe) > 0 {
		sortedUnsafe := append([]string(nil), unsafe...)
		sort.Strings(sortedUnsafe)
		findings = append(findings, newFinding(
			"error", "unsafe-multi-install",
			"Installed integrations are not all declared multi-install safe: "+strings.Join(sortedUnsafe, ", "),
			"", "",
			"Use `specify integration use <key>` to change defaults, or `specify integration switch <key>` only when replacing integrations."))
	}

	manifestFilesByPath := map[string][]string{}
	manifestSummaries := newOrderedManifests()
	attemptedManifestKeys := []string{}
	manifestKeys := append([]string(nil), checkInstalledKeys...)
	if !containsString(manifestKeys, sharedManifestKey) {
		manifestKeys = append(manifestKeys, sharedManifestKey)
	}

	for _, key := range manifestKeys {
		owner := manifestOwner(key)
		if !isSafeManifestKey(key) {
			findings = append(findings, newFinding(
				"error", "integration-key-invalid",
				fmt.Sprintf("Integration key %s cannot be used as a manifest filename.", pyRepr(key)),
				key, INTEGRATION_JSON,
				fmt.Sprintf("Fix %s, then reinstall the integration.", INTEGRATION_JSON)))
			continue
		}

		attemptedManifestKeys = append(attemptedManifestKeys, key)
		manifestPath := filepath.Join(projectRoot, ".specify", "integrations", key+".manifest.json")
		relManifest, _ := lexicalRel(manifestPath, projectRoot)
		manifestRel := filepath.ToSlash(relManifest)

		mf, err := manifest.Load(key, projectRootResolved, false)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				findings = append(findings, newFinding(
					"error", "manifest-missing",
					fmt.Sprintf("Manifest for %s is missing.", owner),
					key, manifestRel,
					manifestSuggestion(key, defaultKey)))
				manifestSummaries.set(key, manifestSummary(manifestPath, projectRoot, false, 0, nil, nil, nil))
				continue
			}
			manifestSummaries.set(key, manifestSummary(manifestPath, projectRoot, false, 0, nil, nil, nil))
			findings = append(findings, newFinding(
				"error", "manifest-unreadable",
				fmt.Sprintf("Manifest for %s is unreadable: %s", owner, err),
				key, manifestRel,
				manifestSuggestion(key, defaultKey)))
			continue
		}

		missing, modified, invalid, validFiles := manifestFileStatus(mf, projectRootResolved, projectRootIsResolved)
		manifestSummaries.set(key, manifestSummary(
			manifestPath, projectRoot, true, len(mf.Files()), missing, modified, invalid))

		for _, rel := range validFiles {
			manifestFilesByPath[rel] = append(manifestFilesByPath[rel], key)
		}
		if len(invalid) > 0 {
			findings = append(findings, newFinding(
				"error", "manifest-paths-invalid",
				fmt.Sprintf("%d unsafe manifest path(s) are recorded for %s.", len(invalid), owner),
				key, manifestRel,
				manifestSuggestion(key, defaultKey)))
		}
		if len(missing) > 0 {
			findings = append(findings, newFinding(
				"error", "managed-files-missing",
				fmt.Sprintf("%d managed file(s) are missing for %s.", len(missing), owner),
				key, "",
				manifestSuggestion(key, defaultKey)))
		}
		if len(modified) > 0 {
			findings = append(findings, newFinding(
				"warning", "managed-files-modified",
				fmt.Sprintf("%d managed file(s) were modified for %s.", len(modified), owner),
				key, "",
				"Review the changes before running `specify integration upgrade --force`."))
		}
	}

	collisionRels := make([]string, 0, len(manifestFilesByPath))
	for rel := range manifestFilesByPath {
		collisionRels = append(collisionRels, rel)
	}
	sort.Strings(collisionRels)
	for _, rel := range collisionRels {
		keys := manifestFilesByPath[rel]
		if len(keys) > 1 {
			sortedKeys := append([]string(nil), keys...)
			sort.Strings(sortedKeys)
			findings = append(findings, newFinding(
				"warning", "managed-file-collision",
				fmt.Sprintf("Managed file '%s' is tracked by multiple integrations: %s.", rel, strings.Join(sortedKeys, ", ")),
				"", rel,
				"Review the manifests before uninstalling or upgrading these integrations."))
		}
	}

	var multiInstallSafe *bool
	if rawInstalledIsList && len(rawInstalledKeys) > 0 {
		v := !(len(checkInstalledKeys) > 1 && len(unsafe) > 0)
		multiInstallSafe = &v
	}
	return buildReport(
		defaultKey, installedKeys, findings, manifestSummaries, multiInstallSafe,
		attemptedManifestKeys, recordedInstalledKeys)
}

// _build_report → buildReport.
func buildReport(
	defaultKey *string,
	installedKeys []string,
	findings []Finding,
	manifests *OrderedManifests,
	multiInstallSafe *bool,
	manifestCheckedKeys []string,
	recordedInstalledKeys []string,
) *Report {
	missingCount := 0
	modifiedCount := 0
	invalidCount := 0
	uncheckedCount := 0
	for _, item := range manifests.values() {
		missingCount += len(item.MissingFiles)
		modifiedCount += len(item.ModifiedFiles)
		invalidCount += len(item.InvalidFiles)
		if !item.Readable {
			uncheckedCount++
		}
	}

	recorded := recordedInstalledKeys
	if recorded == nil {
		recorded = installedKeys
	}
	checked := manifestCheckedKeys
	if checked == nil {
		checked = installedKeys
	}

	return &Report{
		Status:                         computeStatus(findings),
		DefaultIntegration:             defaultKey,
		InstalledIntegrations:          orEmpty(installedKeys),
		RecordedInstalledIntegrations:  orEmpty(recorded),
		ManifestCheckedIntegrations:    orEmpty(checked),
		MultiInstallSafe:               multiInstallSafe,
		SharedTemplatesTargetAlignment: defaultKey,
		MissingManagedFiles:            missingCount,
		ModifiedManagedFiles:           modifiedCount,
		InvalidManifestPaths:           invalidCount,
		UncheckedManifests:             uncheckedCount,
		Manifests:                      manifests,
		Findings:                       findings,
	}
}

// -- registry adapters (INTEGRATION_REGISTRY membership + multi_install_safe) --

func inRegistry(key string) bool {
	return agents.Get(key) != nil
}

func multiInstallSafeKey(key string) bool {
	meta := agents.Get(key)
	return meta != nil && meta.MultiInstallSafe
}

// -- path helpers (shared with scaffold.go) -----------------------------------

// lexicalRel returns the relative path of path against root using purely lexical
// rules (like PurePath.relative_to). ok is false when path is not within root.
func lexicalRel(path, root string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}

// pathParts returns the path components, dropping empty and "." segments while
// keeping ".." (mirrors pathlib's Path.parts on a relative path).
func pathParts(p string) []string {
	raw := strings.Split(filepath.ToSlash(p), "/")
	parts := make([]string, 0, len(raw))
	for _, x := range raw {
		if x == "" || x == "." {
			continue
		}
		parts = append(parts, x)
	}
	return parts
}

// hasDotDotPath reports whether p contains a ".." component.
func hasDotDotPath(p string) bool {
	for _, part := range pathParts(p) {
		if part == ".." {
			return true
		}
	}
	return false
}

func isSymlinkPath(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink != 0
}

func existsPath(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isFilePath(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func isDirPath(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// resolveStrictFalse mimics pathlib.Path.resolve(strict=False): make absolute,
// resolve symlinks for the longest existing prefix, leave the rest normalised.
func resolveStrictFalse(p string) string {
	if !filepath.IsAbs(p) {
		if wd, err := os.Getwd(); err == nil {
			p = filepath.Join(wd, p)
		} else {
			p = filepath.Clean(p)
		}
	}
	var rem []string
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			full := resolved
			for i := len(rem) - 1; i >= 0; i-- {
				full = filepath.Join(full, rem[i])
			}
			return full
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		rem = append(rem, filepath.Base(cur))
		cur = parent
	}
}

// absPath mimics pathlib.Path.absolute(): make absolute without resolving.
func absPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if wd, err := os.Getwd(); err == nil {
		return filepath.Join(wd, p)
	}
	return p
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

func orEmpty(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// pyRepr reproduces Python's repr() for a string, used in the
// "integration-key-invalid" finding message ({key!r}).
func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}
