package models

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	lib "github.com/sorins/go-speckit/internal/bundler/lib"
)

// SUPPORTED_SCHEMA_VERSIONS is the set of manifest schema versions this Spec Kit
// understands.
var SUPPORTED_SCHEMA_VERSIONS = map[string]struct{}{"1.0": {}}

// PRESET_STRATEGIES is the set of valid preset merge strategies.
var PRESET_STRATEGIES = map[string]struct{}{
	"replace": {}, "prepend": {}, "append": {}, "wrap": {},
}

// COMPONENT_KINDS enumerates the component reference kinds a bundle can provide,
// in deterministic order.
var COMPONENT_KINDS = []string{"extensions", "presets", "steps", "workflows"}

// safeBundleID enforces a filesystem-safe slug for a bundle id, which is
// interpolated into artifact filenames (“<id>-<version>.zip“).
var safeBundleID = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$`)

// ComponentRef is a pointer to an existing Spec Kit primitive a bundle installs.
type ComponentRef struct {
	Kind     string // one of COMPONENT_KINDS
	ID       string
	Version  *string
	Source   *string
	Priority *int    // presets only
	Strategy *string // presets only
}

// Label mirrors “ComponentRef.label“.
func (r ComponentRef) Label() string {
	version := "unpinned"
	if r.Version != nil && *r.Version != "" {
		version = *r.Version
	}
	singular := r.Kind
	if len(singular) > 0 {
		singular = singular[:len(singular)-1]
	}
	return fmt.Sprintf("%s:%s@%s", singular, r.ID, version)
}

// IntegrationRef mirrors the “IntegrationRef“ dataclass.
type IntegrationRef struct {
	ID string
}

// Requires mirrors the “Requires“ dataclass.
type Requires struct {
	SpeckitVersion string
	Tools          []string
	MCP            []string
}

// BundleMeta mirrors the “BundleMeta“ dataclass.
type BundleMeta struct {
	ID          string
	Name        string
	Version     string
	Role        string
	Description string
	Author      string
	License     string
}

// BundleManifest mirrors the “BundleManifest“ dataclass (bundle.yml).
type BundleManifest struct {
	SchemaVersion string
	Bundle        BundleMeta
	Requires      Requires
	Integration   *IntegrationRef
	Extensions    []ComponentRef
	Presets       []ComponentRef
	Steps         []ComponentRef
	Workflows     []ComponentRef
	Tags          []string
	SourcePath    *string
}

// Components mirrors the “components“ property: all installable component
// references in deterministic order.
func (m *BundleManifest) Components() []ComponentRef {
	out := make([]ComponentRef, 0, len(m.Extensions)+len(m.Presets)+len(m.Steps)+len(m.Workflows))
	out = append(out, m.Extensions...)
	out = append(out, m.Presets...)
	out = append(out, m.Steps...)
	out = append(out, m.Workflows...)
	return out
}

// BundleManifestFromFile mirrors “BundleManifest.from_file“.
func BundleManifestFromFile(path string) (*BundleManifest, error) {
	data, err := lib.LoadYAML(path)
	if err != nil {
		return nil, err
	}
	manifest, err := BundleManifestFromDict(data)
	if err != nil {
		return nil, err
	}
	p := path
	manifest.SourcePath = &p
	return manifest, nil
}

// BundleManifestFromDict mirrors “BundleManifest.from_dict“.
func BundleManifestFromDict(data any) (*BundleManifest, error) {
	m, ok := asStringMap(data)
	if !ok {
		return nil, newErr("Manifest must be a YAML mapping at the top level.")
	}

	schemaVersion := getStr(m, "schema_version")

	bundleRaw, ok := asStringMap(m["bundle"])
	if !ok {
		return nil, newErr("Manifest is missing the required 'bundle' mapping.")
	}
	meta := BundleMeta{
		ID:          getStr(bundleRaw, "id"),
		Name:        getStr(bundleRaw, "name"),
		Version:     getStr(bundleRaw, "version"),
		Role:        getStr(bundleRaw, "role"),
		Description: getStr(bundleRaw, "description"),
		Author:      getStr(bundleRaw, "author"),
		License:     getStr(bundleRaw, "license"),
	}

	requiresRaw := map[string]any{}
	if raw := m["requires"]; pyTruthy(raw) {
		rm, isMap := asStringMap(raw)
		if !isMap {
			return nil, newErr("'requires' must be a mapping when present.")
		}
		requiresRaw = rm
	}
	tools, err := parseStrList(requiresRaw["tools"], "requires.tools")
	if err != nil {
		return nil, err
	}
	mcp, err := parseStrList(requiresRaw["mcp"], "requires.mcp")
	if err != nil {
		return nil, err
	}
	requires := Requires{
		SpeckitVersion: getStr(requiresRaw, "speckit_version"),
		Tools:          tools,
		MCP:            mcp,
	}

	var integration *IntegrationRef
	if integrationRaw, isMap := asStringMap(m["integration"]); isMap && pyTruthy(integrationRaw["id"]) {
		integration = &IntegrationRef{ID: getStr(integrationRaw, "id")}
	}

	provides := map[string]any{}
	if raw := m["provides"]; pyTruthy(raw) {
		pm, isMap := asStringMap(raw)
		if !isMap {
			return nil, newErr("'provides' must be a mapping when present.")
		}
		provides = pm
	}

	var tags []string
	if raw := m["tags"]; raw != nil {
		tags, err = parseStrList(raw, "tags")
		if err != nil {
			return nil, err
		}
	}

	extensions, err := parseRefs("extensions", provides["extensions"])
	if err != nil {
		return nil, err
	}
	presets, err := parseRefs("presets", provides["presets"])
	if err != nil {
		return nil, err
	}
	steps, err := parseRefs("steps", provides["steps"])
	if err != nil {
		return nil, err
	}
	workflows, err := parseRefs("workflows", provides["workflows"])
	if err != nil {
		return nil, err
	}

	return &BundleManifest{
		SchemaVersion: schemaVersion,
		Bundle:        meta,
		Requires:      requires,
		Integration:   integration,
		Extensions:    extensions,
		Presets:       presets,
		Steps:         steps,
		Workflows:     workflows,
		Tags:          tags,
	}, nil
}

// StructuralErrors mirrors “structural_errors“: a list of human-readable
// structural problems (empty == valid).
func (m *BundleManifest) StructuralErrors() []string {
	errors := []string{}

	if _, ok := SUPPORTED_SCHEMA_VERSIONS[m.SchemaVersion]; !ok {
		sv := m.SchemaVersion
		if sv == "" {
			sv = "<missing>"
		}
		errors = append(errors, fmt.Sprintf(
			"schema_version '%s' is not supported (supported: %s).",
			sv, pyStrListRepr(sortedSet(SUPPORTED_SCHEMA_VERSIONS))))
	}

	required := []struct {
		path  string
		value string
	}{
		{"bundle.id", m.Bundle.ID},
		{"bundle.name", m.Bundle.Name},
		{"bundle.version", m.Bundle.Version},
		{"bundle.role", m.Bundle.Role},
		{"bundle.description", m.Bundle.Description},
		{"bundle.author", m.Bundle.Author},
		{"bundle.license", m.Bundle.License},
		{"requires.speckit_version", m.Requires.SpeckitVersion},
	}
	for _, f := range required {
		if f.value == "" {
			errors = append(errors, fmt.Sprintf("Missing required field: %s.", f.path))
		}
	}

	if m.Bundle.Version != "" && !lib.IsSemver(m.Bundle.Version) {
		errors = append(errors, fmt.Sprintf("bundle.version '%s' is not valid semver.", m.Bundle.Version))
	}

	if m.Bundle.ID != "" && !safeBundleID.MatchString(m.Bundle.ID) {
		errors = append(errors, fmt.Sprintf(
			"bundle.id '%s' must be a slug (lowercase letters, digits, '.', '_', '-'; no path separators).",
			m.Bundle.ID))
	}

	for _, ref := range m.Components() {
		singular := singularKind(ref.Kind)
		if ref.ID == "" {
			errors = append(errors, fmt.Sprintf("A %s entry is missing its 'id'.", singular))
		}
		if ref.Kind != "steps" && (ref.Version == nil || *ref.Version == "") {
			errors = append(errors, fmt.Sprintf("%s '%s' must be pinned to a 'version'.", singular, orUnknown(ref.ID)))
		}
		if ref.Version != nil && *ref.Version != "" && !lib.IsSemver(*ref.Version) {
			errors = append(errors, fmt.Sprintf("%s '%s' has invalid version '%s'.", singular, ref.ID, *ref.Version))
		}
	}

	for _, ref := range m.Presets {
		if ref.Priority == nil {
			errors = append(errors, fmt.Sprintf("preset '%s' must declare an integer 'priority'.", ref.ID))
		}
		if ref.Strategy == nil {
			errors = append(errors, fmt.Sprintf(
				"preset '%s' has invalid strategy 'None' (must be one of %s).",
				ref.ID, pyStrListRepr(sortedSet(PRESET_STRATEGIES))))
		} else if _, ok := PRESET_STRATEGIES[*ref.Strategy]; !ok {
			errors = append(errors, fmt.Sprintf(
				"preset '%s' has invalid strategy '%s' (must be one of %s).",
				ref.ID, *ref.Strategy, pyStrListRepr(sortedSet(PRESET_STRATEGIES))))
		}
	}

	return errors
}

// IsAgnostic mirrors “is_agnostic“.
func (m *BundleManifest) IsAgnostic() bool {
	return m.Integration == nil
}

// singularKind mirrors “kind[:-1]“.
func singularKind(kind string) string {
	if len(kind) == 0 {
		return kind
	}
	return kind[:len(kind)-1]
}

// parseStrList mirrors “_parse_str_list“.
func parseStrList(raw any, fieldName string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := asList(raw)
	if !ok {
		return nil, newErr(fmt.Sprintf("'%s' must be a list of strings when present.", fieldName))
	}
	out := make([]string, len(list))
	for i, item := range list {
		out[i] = pyStr(item)
	}
	return out, nil
}

// parseRefs mirrors “_parse_refs“.
func parseRefs(kind string, raw any) ([]ComponentRef, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := asList(raw)
	if !ok {
		return nil, newErr(fmt.Sprintf("provides.%s must be a list when present.", kind))
	}
	refs := make([]ComponentRef, 0, len(list))
	for _, item := range list {
		im, isMap := asStringMap(item)
		if !isMap {
			return nil, newErr(fmt.Sprintf("Each provides.%s entry must be a mapping.", kind))
		}
		priority, err := parseManifestPriority(kind, im["priority"])
		if err != nil {
			return nil, err
		}
		refs = append(refs, ComponentRef{
			Kind:     kind,
			ID:       getStr(im, "id"),
			Version:  getStrOptionalStrip(im, "version"),
			Source:   getStrOptionalStrip(im, "source"),
			Priority: priority,
			Strategy: getStrOptionalStrip(im, "strategy"),
		})
	}
	return refs, nil
}

// parseManifestPriority mirrors manifest.py “_parse_priority“.
func parseManifestPriority(kind string, raw any) (*int, error) {
	if raw == nil {
		return nil, nil
	}
	n, ok := pyIntValue(raw)
	if !ok {
		return nil, newErr(fmt.Sprintf("provides.%s priority must be an integer, got %s.", kind, pyRepr(raw)))
	}
	return &n, nil
}

// sortedSet mirrors “sorted(a_set)“.
func sortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// pyStrListRepr mirrors “repr(list_of_str)“ -> “['a', 'b']“.
func pyStrListRepr(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = pyStrRepr(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
