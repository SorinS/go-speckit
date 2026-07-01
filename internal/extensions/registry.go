package extensions

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// registrySchemaVersion mirrors ExtensionRegistry.SCHEMA_VERSION.
const registrySchemaVersion = "1.0"

// registryFile mirrors ExtensionRegistry.REGISTRY_FILE.
const registryFile = ".registry"

// RegEntry is an ordered (id, metadata) pair returned by the registry listing
// methods. Metadata preserves JSON key order.
type RegEntry struct {
	ID   string
	Meta *OrderedJSON
}

// ExtensionRegistry manages the registry of installed extensions. Ports the
// Python ExtensionRegistry.
type ExtensionRegistry struct {
	extensionsDir string
	registryPath  string
	data          *OrderedJSON
}

// NewExtensionRegistry initializes the registry rooted at extensionsDir
// (.specify/extensions/). Ports ExtensionRegistry.__init__.
func NewExtensionRegistry(extensionsDir string) *ExtensionRegistry {
	r := &ExtensionRegistry{
		extensionsDir: extensionsDir,
		registryPath:  filepath.Join(extensionsDir, registryFile),
	}
	r.data = r.load()
	return r
}

func freshRegistryData() *OrderedJSON {
	d := NewOrderedJSON()
	d.Set("schema_version", registrySchemaVersion)
	d.Set("extensions", NewOrderedJSON())
	return d
}

// load reads the registry from disk. Ports ExtensionRegistry._load.
func (r *ExtensionRegistry) load() *OrderedJSON {
	if _, err := os.Stat(r.registryPath); err != nil {
		return freshRegistryData()
	}
	raw, err := os.ReadFile(r.registryPath)
	if err != nil {
		return freshRegistryData()
	}
	parsed, err := decodeJSONOrdered(raw)
	if err != nil {
		return freshRegistryData()
	}
	data, ok := parsed.(*OrderedJSON)
	if !ok {
		return freshRegistryData()
	}
	// Normalize extensions field (handles corrupted extensions value).
	if ext, ok := data.Get("extensions"); !ok {
		data.Set("extensions", NewOrderedJSON())
	} else if _, ok := ext.(*OrderedJSON); !ok {
		data.Set("extensions", NewOrderedJSON())
	}
	return data
}

// save writes the registry to disk. Ports ExtensionRegistry._save.
func (r *ExtensionRegistry) save() error {
	if err := os.MkdirAll(r.extensionsDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.registryPath, []byte(encodeJSONPython(r.data)), 0o644)
}

// extensions returns the extensions OrderedJSON, creating it if missing/corrupted.
func (r *ExtensionRegistry) extensions() *OrderedJSON {
	if v, ok := r.data.Get("extensions"); ok {
		if m, ok := v.(*OrderedJSON); ok {
			return m
		}
	}
	m := NewOrderedJSON()
	r.data.Set("extensions", m)
	return m
}

// isoformatUTCNow mirrors datetime.now(timezone.utc).isoformat().
func isoformatUTCNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")
}

// Add adds an extension to the registry. Ports ExtensionRegistry.add.
func (r *ExtensionRegistry) Add(extensionID string, metadata *OrderedJSON) error {
	entry := deepCopyOJ(metadata).(*OrderedJSON)
	entry.Set("installed_at", isoformatUTCNow())
	r.extensions().Set(extensionID, entry)
	return r.save()
}

// Update merges metadata into an existing entry, preserving installed_at. Ports
// ExtensionRegistry.update. Returns an error mirroring the Python KeyError when
// the extension is not installed.
func (r *ExtensionRegistry) Update(extensionID string, metadata *OrderedJSON) error {
	ext := r.extensions()
	existingVal, ok := ext.Get(extensionID)
	if !ok {
		return errors.New("Extension '" + extensionID + "' is not installed")
	}
	existing, ok := existingVal.(*OrderedJSON)
	if !ok {
		existing = NewOrderedJSON()
	}
	merged := deepCopyOJ(existing).(*OrderedJSON)
	for _, k := range metadata.Keys() {
		v, _ := metadata.Get(k)
		merged.Set(k, deepCopyOJ(v))
	}
	if v, ok := existing.Get("installed_at"); ok {
		merged.Set("installed_at", v)
	} else {
		merged.Delete("installed_at")
	}
	ext.Set(extensionID, merged)
	return r.save()
}

// Restore replaces an entry with a complete backup without touching timestamps.
// Ports ExtensionRegistry.restore.
func (r *ExtensionRegistry) Restore(extensionID string, metadata *OrderedJSON) error {
	if metadata == nil {
		return errors.New("Cannot restore '" + extensionID + "': metadata must be a dict")
	}
	r.extensions().Set(extensionID, deepCopyOJ(metadata).(*OrderedJSON))
	return r.save()
}

// Remove deletes an extension from the registry. Ports ExtensionRegistry.remove.
func (r *ExtensionRegistry) Remove(extensionID string) error {
	ext := r.extensions()
	if ext.Has(extensionID) {
		ext.Delete(extensionID)
		return r.save()
	}
	return nil
}

// Get returns a deep copy of an extension's metadata, or nil for missing or
// corrupted (non-object) entries. Ports ExtensionRegistry.get.
func (r *ExtensionRegistry) Get(extensionID string) *OrderedJSON {
	ext := r.extensions()
	v, ok := ext.Get(extensionID)
	if !ok {
		return nil
	}
	m, ok := v.(*OrderedJSON)
	if !ok {
		return nil
	}
	return deepCopyOJ(m).(*OrderedJSON)
}

// List returns all installed extensions with object metadata, deep-copied and
// in registry order. Corrupted (non-object) entries are filtered out. Ports
// ExtensionRegistry.list.
func (r *ExtensionRegistry) List() []RegEntry {
	ext := r.extensions()
	out := []RegEntry{}
	for _, id := range ext.Keys() {
		v, _ := ext.Get(id)
		m, ok := v.(*OrderedJSON)
		if !ok {
			continue
		}
		out = append(out, RegEntry{ID: id, Meta: deepCopyOJ(m).(*OrderedJSON)})
	}
	return out
}

// Keys returns all extension IDs including corrupted entries. Ports
// ExtensionRegistry.keys.
func (r *ExtensionRegistry) Keys() []string {
	return r.extensions().Keys()
}

// IsInstalled reports whether an extension is installed. Ports
// ExtensionRegistry.is_installed.
func (r *ExtensionRegistry) IsInstalled(extensionID string) bool {
	return r.extensions().Has(extensionID)
}

// ListByPriority returns installed extensions sorted by (priority, id). Ports
// ExtensionRegistry.list_by_priority.
func (r *ExtensionRegistry) ListByPriority(includeDisabled bool) []RegEntry {
	ext := r.extensions()
	sortable := []RegEntry{}
	for _, id := range ext.Keys() {
		v, _ := ext.Get(id)
		m, ok := v.(*OrderedJSON)
		if !ok {
			continue
		}
		if !includeDisabled && !getBoolOr(m.asStringMapView(), "enabled", true) {
			continue
		}
		metaCopy := deepCopyOJ(m).(*OrderedJSON)
		metaCopy.Set("priority", normalizePriority(metaCopy.GetOr("priority", 10), DefaultHookPriority))
		sortable = append(sortable, RegEntry{ID: id, Meta: metaCopy})
	}
	sort.SliceStable(sortable, func(i, j int) bool {
		pi, _ := pyInt(sortable[i].Meta.GetOr("priority", 10))
		pj, _ := pyInt(sortable[j].Meta.GetOr("priority", 10))
		if pi != pj {
			return pi < pj
		}
		return sortable[i].ID < sortable[j].ID
	})
	return sortable
}
