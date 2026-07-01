package presets

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// errNotInRegistry mirrors the KeyError raised by PresetRegistry.update when a
// preset is absent.
var errNotInRegistry = errors.New("preset not found in registry")

// PresetRegistry manages the registry of installed presets (.registry JSON).
type PresetRegistry struct {
	packsDir     string
	registryPath string
	data         *orderedObject
}

const presetRegistryFile = ".registry"

// NewPresetRegistry initializes a registry rooted at packsDir
// (.specify/presets/).
func NewPresetRegistry(packsDir string) *PresetRegistry {
	registryPath := filepath.Join(packsDir, presetRegistryFile)
	return &PresetRegistry{
		packsDir:     packsDir,
		registryPath: registryPath,
		data:         loadRegistryData(registryPath, "presets"),
	}
}

func (r *PresetRegistry) presets() *orderedObject {
	if o, ok := r.data.GetOr("presets", nil).(*orderedObject); ok {
		return o
	}
	o := newOrderedObject()
	r.data.Set("presets", o)
	return o
}

func (r *PresetRegistry) save() error {
	if err := os.MkdirAll(r.packsDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.registryPath, pyDump(r.data, 2), 0o644)
}

// add records a preset, stamping installed_at with the current UTC time.
func (r *PresetRegistry) add(packID string, metadata *orderedObject) error {
	entry := deepCopyOrdered(metadata).(*orderedObject)
	entry.Set("installed_at", isoformatUTC(time.Now()))
	r.presets().Set(packID, entry)
	return r.save()
}

// remove deletes a preset from the registry (no-op if absent/corrupted).
func (r *PresetRegistry) remove(packID string) error {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return nil
	}
	if !packs.Has(packID) {
		return nil
	}
	packs.Delete(packID)
	return r.save()
}

// update merges updates into the existing entry, preserving installed_at and any
// unspecified fields. Returns errNotInRegistry when the preset is absent.
func (r *PresetRegistry) update(packID string, updates *orderedObject) error {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok || !packs.Has(packID) {
		return errNotInRegistry
	}
	existing, ok := packs.GetOr(packID, nil).(*orderedObject)
	if !ok {
		existing = newOrderedObject()
	}
	_, hadInstalledAt := existing.Get("installed_at")
	installedAt, _ := existing.Get("installed_at")

	merged := deepCopyOrdered(existing).(*orderedObject)
	for _, k := range updates.Keys() {
		v, _ := updates.Get(k)
		merged.Set(k, deepCopyOrdered(v))
	}
	if hadInstalledAt {
		merged.Set("installed_at", installedAt)
	} else {
		merged.Delete("installed_at")
	}
	packs.Set(packID, merged)
	return r.save()
}

// restore writes a complete metadata entry without touching timestamps.
func (r *PresetRegistry) restore(packID string, metadata *orderedObject) error {
	if metadata == nil {
		return errors.New("cannot restore '" + packID + "': metadata must be a dict")
	}
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		packs = newOrderedObject()
		r.data.Set("presets", packs)
	}
	packs.Set(packID, deepCopyOrdered(metadata).(*orderedObject))
	return r.save()
}

// get returns a deep copy of a preset's metadata, or nil if missing/corrupted.
func (r *PresetRegistry) get(packID string) *orderedObject {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return nil
	}
	entry, ok := packs.GetOr(packID, nil).(*orderedObject)
	if !ok {
		return nil
	}
	return deepCopyOrdered(entry).(*orderedObject)
}

// list returns all installed presets with valid dict metadata (deep copies),
// preserving insertion order. Corrupted (non-dict) entries are filtered out.
func (r *PresetRegistry) list() []registryEntry {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return nil
	}
	var out []registryEntry
	for _, id := range packs.Keys() {
		meta, ok := packs.GetOr(id, nil).(*orderedObject)
		if !ok {
			continue
		}
		out = append(out, registryEntry{ID: id, Meta: deepCopyOrdered(meta).(*orderedObject)})
	}
	return out
}

// keys returns all preset IDs, including corrupted entries.
func (r *PresetRegistry) keys() map[string]bool {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return map[string]bool{}
	}
	out := map[string]bool{}
	for _, k := range packs.Keys() {
		out[k] = true
	}
	return out
}

// listByPriority returns installed presets sorted by (priority, id).
func (r *PresetRegistry) listByPriority(includeDisabled bool) []registryEntry {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return nil
	}
	return registryListByPriority(packs, includeDisabled)
}

// isInstalled reports whether a preset is tracked in the registry.
func (r *PresetRegistry) isInstalled(packID string) bool {
	packs, ok := r.data.GetOr("presets", nil).(*orderedObject)
	if !ok {
		return false
	}
	return packs.Has(packID)
}
