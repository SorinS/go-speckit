package models

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	lib "github.com/sorins/go-speckit/internal/bundler/lib"
)

// RECORDS_FILENAME is the on-disk name of the installed-bundle records file.
const RECORDS_FILENAME = "bundle-records.json"

// RECORDS_SCHEMA_VERSION is the records file schema version this Spec Kit writes.
const RECORDS_SCHEMA_VERSION = "1.0"

// InstalledBundleRecord mirrors the “InstalledBundleRecord“ dataclass:
// provenance for precise list/remove/update.
type InstalledBundleRecord struct {
	BundleID              string
	Version               string
	ContributedComponents []ComponentRef
	InstalledAt           string
}

// NewInstalledBundleRecord mirrors “InstalledBundleRecord.create“. An empty
// installedAt is replaced with the current UTC time.
func NewInstalledBundleRecord(bundleID, version string, components []ComponentRef, installedAt string) InstalledBundleRecord {
	if installedAt == "" {
		installedAt = utcNow()
	}
	comps := make([]ComponentRef, len(components))
	copy(comps, components)
	return InstalledBundleRecord{
		BundleID:              bundleID,
		Version:               version,
		ContributedComponents: comps,
		InstalledAt:           installedAt,
	}
}

// ToDict mirrors “InstalledBundleRecord.to_dict“.
func (r InstalledBundleRecord) ToDict() map[string]any {
	components := make([]any, len(r.ContributedComponents))
	for i, c := range r.ContributedComponents {
		components[i] = componentToDict(c)
	}
	return map[string]any{
		"bundle_id":              r.BundleID,
		"version":                r.Version,
		"installed_at":           r.InstalledAt,
		"contributed_components": components,
	}
}

// InstalledBundleRecordFromDict mirrors “InstalledBundleRecord.from_dict“.
func InstalledBundleRecordFromDict(data any) (InstalledBundleRecord, error) {
	m, ok := asStringMap(data)
	if !ok {
		return InstalledBundleRecord{}, newErr("Each installed-bundle record must be a mapping.")
	}
	componentsRaw := m["contributed_components"]
	if !pyTruthy(componentsRaw) {
		componentsRaw = []any{}
	}
	componentsList, isList := asList(componentsRaw)
	if !isList {
		return InstalledBundleRecord{}, newErr("Corrupt record: 'contributed_components' must be a list.")
	}
	bundleID := getStr(m, "bundle_id")
	version := getStr(m, "version")
	if bundleID == "" {
		return InstalledBundleRecord{}, newErr(
			"Corrupt records file: an installed-bundle record is missing its 'bundle_id'.")
	}
	if version == "" {
		return InstalledBundleRecord{}, newErr(fmt.Sprintf(
			"Corrupt records file: record for bundle '%s' is missing its 'version'.", bundleID))
	}
	components := make([]ComponentRef, 0, len(componentsList))
	for _, c := range componentsList {
		ref, err := componentFromDict(c)
		if err != nil {
			return InstalledBundleRecord{}, err
		}
		components = append(components, ref)
	}
	return InstalledBundleRecord{
		BundleID:              bundleID,
		Version:               version,
		InstalledAt:           getStr(m, "installed_at"),
		ContributedComponents: components,
	}, nil
}

// RecordsPath mirrors “records_path“.
func RecordsPath(projectRoot string) string {
	return filepath.Join(projectRoot, ".specify", RECORDS_FILENAME)
}

// checkSchemaVersion mirrors “_check_schema_version“.
func checkSchemaVersion(value any, path string, required bool) error {
	if value == nil {
		if required {
			return newErr(fmt.Sprintf(
				"Corrupt records file: %s — missing 'schema_version'. Expected version %s.",
				path, RECORDS_SCHEMA_VERSION))
		}
		return nil
	}
	seen := strings.TrimSpace(pyStr(value))
	if firstSegment(seen) != firstSegment(RECORDS_SCHEMA_VERSION) {
		return newErr(fmt.Sprintf(
			"Unsupported records schema version '%s' at %s; this Spec Kit understands version %s. "+
				"The file may have been written by a newer version or is corrupt.",
			seen, path, RECORDS_SCHEMA_VERSION))
	}
	return nil
}

// firstSegment mirrors “value.split(".")[0]“.
func firstSegment(value string) string {
	if i := strings.IndexByte(value, '.'); i >= 0 {
		return value[:i]
	}
	return value
}

// LoadRecords mirrors “load_records“.
func LoadRecords(projectRoot string) ([]InstalledBundleRecord, error) {
	// Defense in depth (mirrors the write path's within= confinement): refuse to
	// read through a symlinked or traversal-escaping .specify that resolves
	// outside projectRoot.
	path, err := lib.EnsureWithin(projectRoot, RecordsPath(projectRoot))
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return []InstalledBundleRecord{}, nil
	}
	data, err := lib.LoadJSON(path)
	if err != nil {
		return nil, err
	}
	m, ok := asStringMap(data)
	if !ok {
		return nil, newErr(fmt.Sprintf("Corrupt records file: %s", path))
	}
	if err := checkSchemaVersion(m["schema_version"], path, true); err != nil {
		return nil, err
	}
	bundlesRaw := m["bundles"]
	if !pyTruthy(bundlesRaw) {
		bundlesRaw = []any{}
	}
	bundles, isList := asList(bundlesRaw)
	if !isList {
		return nil, newErr(fmt.Sprintf("Corrupt records file: %s — 'bundles' must be a list.", path))
	}
	records := make([]InstalledBundleRecord, 0, len(bundles))
	for _, item := range bundles {
		rec, err := InstalledBundleRecordFromDict(item)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

// componentJSON, recordJSON and recordsFileJSON are ordered serialization
// structs. json.Marshal preserves field declaration order, reproducing Python's
// insertion-ordered “to_dict“ + “json.dump(sort_keys=False)“ output
// byte-for-byte. omitempty on the pointer fields reproduces the "only if not
// None" emission in “_component_to_dict“.
type componentJSON struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	Version  *string `json:"version,omitempty"`
	Source   *string `json:"source,omitempty"`
	Priority *int    `json:"priority,omitempty"`
	Strategy *string `json:"strategy,omitempty"`
}

type recordJSON struct {
	BundleID              string          `json:"bundle_id"`
	Version               string          `json:"version"`
	InstalledAt           string          `json:"installed_at"`
	ContributedComponents []componentJSON `json:"contributed_components"`
}

type recordsFileJSON struct {
	SchemaVersion string       `json:"schema_version"`
	UpdatedAt     string       `json:"updated_at"`
	Bundles       []recordJSON `json:"bundles"`
}

// SaveRecords mirrors “save_records“.
func SaveRecords(projectRoot string, records []InstalledBundleRecord) error {
	bundles := make([]recordJSON, 0, len(records))
	for _, r := range records {
		components := make([]componentJSON, 0, len(r.ContributedComponents))
		for _, c := range r.ContributedComponents {
			components = append(components, componentJSON{
				Kind:     c.Kind,
				ID:       c.ID,
				Version:  c.Version,
				Source:   c.Source,
				Priority: c.Priority,
				Strategy: c.Strategy,
			})
		}
		bundles = append(bundles, recordJSON{
			BundleID:              r.BundleID,
			Version:               r.Version,
			InstalledAt:           r.InstalledAt,
			ContributedComponents: components,
		})
	}
	payload := recordsFileJSON{
		SchemaVersion: RECORDS_SCHEMA_VERSION,
		UpdatedAt:     utcNow(),
		Bundles:       bundles,
	}
	_, err := lib.DumpJSON(RecordsPath(projectRoot), payload, projectRoot)
	return err
}

// FindRecord mirrors “find_record“.
func FindRecord(records []InstalledBundleRecord, bundleID string) *InstalledBundleRecord {
	for i := range records {
		if records[i].BundleID == bundleID {
			return &records[i]
		}
	}
	return nil
}

// UpsertRecord mirrors “upsert_record“: a new list with record replacing any
// same-id record (append otherwise).
func UpsertRecord(records []InstalledBundleRecord, record InstalledBundleRecord) []InstalledBundleRecord {
	updated := make([]InstalledBundleRecord, 0, len(records)+1)
	for _, r := range records {
		if r.BundleID != record.BundleID {
			updated = append(updated, r)
		}
	}
	updated = append(updated, record)
	return updated
}

// RemoveRecord mirrors “remove_record“.
func RemoveRecord(records []InstalledBundleRecord, bundleID string) []InstalledBundleRecord {
	updated := make([]InstalledBundleRecord, 0, len(records))
	for _, r := range records {
		if r.BundleID != bundleID {
			updated = append(updated, r)
		}
	}
	return updated
}

// ComponentsStillNeeded mirrors “components_still_needed“: the set of
// “(kind, id)“ component keys required by bundles other than the excluded one.
// Each key is a “[2]string“ of “{kind, id}“.
func ComponentsStillNeeded(records []InstalledBundleRecord, excludeBundleID string) map[[2]string]struct{} {
	needed := map[[2]string]struct{}{}
	for _, record := range records {
		if record.BundleID == excludeBundleID {
			continue
		}
		for _, component := range record.ContributedComponents {
			needed[[2]string{component.Kind, component.ID}] = struct{}{}
		}
	}
	return needed
}

// componentToDict mirrors “_component_to_dict“.
func componentToDict(ref ComponentRef) map[string]any {
	data := map[string]any{"kind": ref.Kind, "id": ref.ID}
	if ref.Version != nil {
		data["version"] = *ref.Version
	}
	if ref.Source != nil {
		data["source"] = *ref.Source
	}
	if ref.Priority != nil {
		data["priority"] = *ref.Priority
	}
	if ref.Strategy != nil {
		data["strategy"] = *ref.Strategy
	}
	return data
}

// componentFromDict mirrors “_component_from_dict“.
func componentFromDict(data any) (ComponentRef, error) {
	m, ok := asStringMap(data)
	if !ok {
		return ComponentRef{}, newErr("Each contributed component must be a mapping.")
	}
	kind := getStr(m, "kind")
	cid := getStr(m, "id")
	if !containsString(COMPONENT_KINDS, kind) {
		return ComponentRef{}, newErr(fmt.Sprintf(
			"Corrupt records file: component 'kind' must be one of %s, got %s.",
			pyStrListRepr(COMPONENT_KINDS), pyRepr(kindOrMissing(kind))))
	}
	if cid == "" {
		return ComponentRef{}, newErr(
			"Corrupt records file: a contributed component is missing its 'id'.")
	}
	priority, err := parseRecordPriority(m["priority"])
	if err != nil {
		return ComponentRef{}, err
	}
	return ComponentRef{
		Kind:     kind,
		ID:       cid,
		Version:  getStrOptional(m, "version"),
		Source:   getStrOptional(m, "source"),
		Priority: priority,
		Strategy: getStrOptional(m, "strategy"),
	}, nil
}

// kindOrMissing mirrors “kind or '<missing>'“.
func kindOrMissing(kind string) string {
	if kind == "" {
		return "<missing>"
	}
	return kind
}

// parseRecordPriority mirrors records.py “_parse_priority“.
func parseRecordPriority(raw any) (*int, error) {
	if raw == nil {
		return nil, nil
	}
	n, ok := pyIntValue(raw)
	if !ok {
		return nil, newErr(fmt.Sprintf("Component priority must be an integer, got %s.", pyRepr(raw)))
	}
	return &n, nil
}

func containsString(list []string, value string) bool {
	for _, s := range list {
		if s == value {
			return true
		}
	}
	return false
}

// utcNow mirrors “_utc_now“.
func utcNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}
