// Package models holds the Spec Kit bundler data models: the catalog source
// stack and catalog entries, the bundle manifest (bundle.yml), and the
// installed-bundle records persisted at .specify/bundle-records.json.
//
// It is a faithful 1:1 port of specify_cli.bundler.models. Structural
// validation lives here; reference resolution against a catalog stack lives in
// the validator/resolver services.
package models

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	lib "github.com/sorins/go-speckit/internal/bundler/lib"
)

// CONFIG_FILENAME is the on-disk name of a catalog source-stack config.
const CONFIG_FILENAME = "bundle-catalogs.yml"

// InstallPolicy mirrors the catalog source install policy enum.
type InstallPolicy string

const (
	// InstallPolicyInstallAllowed permits installing bundles from a source.
	InstallPolicyInstallAllowed InstallPolicy = "install-allowed"
	// InstallPolicyDiscoveryOnly allows search/resolve but not install.
	InstallPolicyDiscoveryOnly InstallPolicy = "discovery-only"
)

// installPolicyMembers preserves Python enum declaration order (used to render
// “[p.value for p in cls]“ in the parse error verbatim).
var installPolicyMembers = []InstallPolicy{InstallPolicyInstallAllowed, InstallPolicyDiscoveryOnly}

// ParseInstallPolicy mirrors “InstallPolicy.parse“.
func ParseInstallPolicy(value any) (InstallPolicy, error) {
	// str(value or "").strip()
	text := ""
	if pyTruthy(value) {
		text = pyStr(value)
	}
	text = strings.TrimSpace(text)
	for _, policy := range installPolicyMembers {
		if string(policy) == text {
			return policy, nil
		}
	}
	return "", newErr(fmt.Sprintf(
		"Invalid install_policy '%s' (must be one of ['install-allowed', 'discovery-only']).",
		pyStr(value)))
}

// Scope mirrors the catalog source precedence scope enum.
type Scope string

const (
	// ScopeProject is the highest-precedence scope.
	ScopeProject Scope = "project"
	// ScopeUser is the middle-precedence scope.
	ScopeUser Scope = "user"
	// ScopeBuiltin is the fallback scope.
	ScopeBuiltin Scope = "built-in"
)

// BUILTIN_DEFAULT_STACK is the built-in default source stack, used when no
// project/user config overrides it.
var BUILTIN_DEFAULT_STACK = []map[string]any{
	{"id": "default", "url": "builtin://default", "priority": 1,
		"install_policy": string(InstallPolicyInstallAllowed)},
	{"id": "community", "url": "builtin://community", "priority": 2,
		"install_policy": string(InstallPolicyDiscoveryOnly)},
}

// CatalogSource is a single catalog source (priority + install policy + scope).
type CatalogSource struct {
	ID            string
	URL           string
	Priority      int
	InstallPolicy InstallPolicy
	Scope         Scope
}

// InstallAllowed mirrors the “install_allowed“ property.
func (s CatalogSource) InstallAllowed() bool {
	return s.InstallPolicy == InstallPolicyInstallAllowed
}

// CatalogSourceFromDict mirrors “CatalogSource.from_dict“.
func CatalogSourceFromDict(data any, scope Scope) (CatalogSource, error) {
	m, ok := asStringMap(data)
	if !ok {
		return CatalogSource{}, newErr("Each catalog source must be a mapping.")
	}
	sourceID := getStr(m, "id")
	url := getStr(m, "url")
	if sourceID == "" {
		return CatalogSource{}, newErr("A catalog source is missing its 'id'.")
	}
	if url == "" {
		return CatalogSource{}, newErr(fmt.Sprintf("Catalog source '%s' is missing its 'url'.", sourceID))
	}
	priorityRaw, present := m["priority"]
	if !present || priorityRaw == nil {
		return CatalogSource{}, newErr(fmt.Sprintf("Catalog source '%s' is missing its 'priority'.", sourceID))
	}
	priority, valid := pyIntValue(priorityRaw)
	if !valid {
		return CatalogSource{}, newErr(fmt.Sprintf(
			"Catalog source '%s' has a non-integer priority: %s.", sourceID, pyRepr(priorityRaw)))
	}
	policy, err := ParseInstallPolicy(m["install_policy"])
	if err != nil {
		return CatalogSource{}, err
	}
	return CatalogSource{
		ID:            sourceID,
		URL:           url,
		Priority:      priority,
		InstallPolicy: policy,
		Scope:         scope,
	}, nil
}

// ToDict mirrors “CatalogSource.to_dict“ (scope is intentionally omitted).
func (s CatalogSource) ToDict() map[string]any {
	return map[string]any{
		"id":             s.ID,
		"url":            s.URL,
		"priority":       s.Priority,
		"install_policy": string(s.InstallPolicy),
	}
}

// parseTags mirrors “_parse_tags“.
func parseTags(value any, entryID string) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	list, ok := asList(value)
	if !ok {
		return nil, newErr(fmt.Sprintf("Catalog entry '%s': 'tags' must be a list of strings.", entryID))
	}
	tags := make([]string, len(list))
	for i, t := range list {
		tags[i] = pyStr(t)
	}
	return tags, nil
}

// parseVerified mirrors “_parse_verified“.
func parseVerified(value any, entryID string) (bool, error) {
	if b, ok := value.(bool); ok {
		return b, nil
	}
	return false, newErr(fmt.Sprintf(
		"Catalog entry '%s': 'verified' must be a boolean (true/false).", entryID))
}

// CatalogEntry mirrors the “CatalogEntry“ dataclass.
type CatalogEntry struct {
	ID                     string
	Name                   string
	Version                string
	Role                   string
	Description            string
	Author                 string
	License                string
	DownloadURL            string
	RequiresSpeckitVersion string
	Provides               map[string]any
	Repository             *string
	Tags                   []string
	Verified               bool
	// Resolution provenance (filled in by the catalog stack at lookup time):
	SourceID     *string
	SourcePolicy *InstallPolicy
}

// CatalogEntryFromDict mirrors “CatalogEntry.from_dict“.
func CatalogEntryFromDict(data any) (CatalogEntry, error) {
	m, ok := asStringMap(data)
	if !ok {
		return CatalogEntry{}, newErr("Each catalog entry must be a mapping.")
	}
	entryID := getStr(m, "id")

	requires := map[string]any{}
	if rawRequires := m["requires"]; pyTruthy(rawRequires) {
		rm, isMap := asStringMap(rawRequires)
		if !isMap {
			return CatalogEntry{}, newErr(fmt.Sprintf(
				"Catalog entry '%s': 'requires' must be a mapping when present.", orUnknown(entryID)))
		}
		requires = rm
	}

	provides := map[string]any{}
	if rawProvides := m["provides"]; pyTruthy(rawProvides) {
		pm, isMap := asStringMap(rawProvides)
		if !isMap {
			return CatalogEntry{}, newErr(fmt.Sprintf(
				"Catalog entry '%s': 'provides' must be a mapping when present.", orUnknown(entryID)))
		}
		provides = pm
	}

	tags, err := parseTags(m["tags"], entryID)
	if err != nil {
		return CatalogEntry{}, err
	}
	verifiedRaw, present := m["verified"]
	if !present {
		verifiedRaw = false
	}
	verified, err := parseVerified(verifiedRaw, entryID)
	if err != nil {
		return CatalogEntry{}, err
	}

	// dict(provides_raw): a shallow copy, values left uncoerced.
	providesCopy := make(map[string]any, len(provides))
	for k, v := range provides {
		providesCopy[k] = v
	}

	return CatalogEntry{
		ID:                     entryID,
		Name:                   getStr(m, "name"),
		Version:                getStr(m, "version"),
		Role:                   getStr(m, "role"),
		Description:            getStr(m, "description"),
		Author:                 getStr(m, "author"),
		License:                getStr(m, "license"),
		DownloadURL:            getStr(m, "download_url"),
		RequiresSpeckitVersion: getStr(requires, "speckit_version"),
		Provides:               providesCopy,
		Repository:             getStrOptional(m, "repository"),
		Tags:                   tags,
		Verified:               verified,
	}, nil
}

// orUnknown mirrors “entry_id or '<unknown>'“.
func orUnknown(id string) string {
	if id == "" {
		return "<unknown>"
	}
	return id
}

// WithProvenance mirrors “CatalogEntry.with_provenance“.
func (e CatalogEntry) WithProvenance(source CatalogSource) CatalogEntry {
	out := e
	sid := source.ID
	out.SourceID = &sid
	pol := source.InstallPolicy
	out.SourcePolicy = &pol
	return out
}

// LoadCatalogPayload mirrors “load_catalog_payload“: parse a catalog JSON
// payload into “{bundle_id: CatalogEntry}“.
func LoadCatalogPayload(data any) (map[string]CatalogEntry, error) {
	m, ok := asStringMap(data)
	if !ok {
		return nil, newErr("Catalog payload must be a JSON object.")
	}
	bundlesRaw, isMap := asStringMap(m["bundles"])
	if !isMap {
		return nil, newErr("Catalog payload is missing a 'bundles' object.")
	}
	entries := make(map[string]CatalogEntry, len(bundlesRaw))
	for bundleID, entryRaw := range bundlesRaw {
		key := bundleID
		entry, err := CatalogEntryFromDict(entryRaw)
		if err != nil {
			return nil, err
		}
		if entry.ID == "" {
			return nil, newErr(fmt.Sprintf("Catalog entry for '%s' is missing its 'id' field.", key))
		}
		if entry.ID != key {
			return nil, newErr(fmt.Sprintf("Catalog entry id mismatch: key '%s' != entry id '%s'.", key, entry.ID))
		}
		entries[key] = entry
	}
	return entries, nil
}

// LoadSourceStack mirrors “load_source_stack“: build the effective,
// priority-sorted source stack (project > user > built-in). An empty
// userConfigDir means "no user config" (Python “None“).
func LoadSourceStack(projectRoot string, userConfigDir string) ([]CatalogSource, error) {
	byID := map[string]CatalogSource{}

	// Lowest precedence first; later writes override earlier ones for the same id.
	for _, raw := range BUILTIN_DEFAULT_STACK {
		src, err := CatalogSourceFromDict(raw, ScopeBuiltin)
		if err != nil {
			return nil, err
		}
		byID[src.ID] = src
	}

	if userConfigDir != "" {
		if err := mergeConfig(byID, filepath.Join(userConfigDir, CONFIG_FILENAME), ScopeUser); err != nil {
			return nil, err
		}
	}

	// Confine the project-scoped read: refuse a symlinked .specify/ that
	// resolves outside the project root (consistent with other guarded reads).
	projectConfig := filepath.Join(projectRoot, ".specify", CONFIG_FILENAME)
	if fileExists(projectConfig) {
		if _, err := lib.EnsureWithin(projectRoot, projectConfig); err != nil {
			return nil, err
		}
	}
	if err := mergeConfig(byID, projectConfig, ScopeProject); err != nil {
		return nil, err
	}

	result := make([]CatalogSource, 0, len(byID))
	for _, src := range byID {
		result = append(result, src)
	}
	// sorted(..., key=lambda s: (s.priority, s.id)); ids are unique so this is a
	// total order (stability is irrelevant).
	sort.Slice(result, func(i, j int) bool {
		if result[i].Priority != result[j].Priority {
			return result[i].Priority < result[j].Priority
		}
		return result[i].ID < result[j].ID
	})
	return result, nil
}

// mergeConfig mirrors “_merge_config“.
func mergeConfig(byID map[string]CatalogSource, configPath string, scope Scope) error {
	if !fileExists(configPath) {
		return nil
	}
	data, err := lib.LoadYAML(configPath)
	if err != nil {
		return err
	}
	var catalogs any
	if dm, ok := asStringMap(data); ok {
		catalogs = dm["catalogs"]
	}
	if !pyTruthy(catalogs) {
		return nil
	}
	items, ok := asList(catalogs)
	if !ok {
		// A mapping is iterated by key in Python; each key is then rejected by
		// from_dict. Iterate keys to preserve that behavior; any other truthy
		// non-iterable is treated as empty rather than crashing.
		if cm, isMap := asStringMap(catalogs); isMap {
			items = make([]any, 0, len(cm))
			for k := range cm {
				items = append(items, k)
			}
		} else {
			return nil
		}
	}
	for _, raw := range items {
		src, err := CatalogSourceFromDict(raw, scope)
		if err != nil {
			return err
		}
		byID[src.ID] = src
	}
	return nil
}

// fileExists mirrors “Path.exists()“ (follows symlinks; a broken symlink is
// not considered to exist).
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
