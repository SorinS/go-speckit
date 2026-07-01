// This file ports catalog_stack.py: aggregate bundle entries across sources with
// precedence + policy.
//
// Loads each source's catalog payload (via an injectable fetcher so tests stay
// offline), then resolves a bundle id to the highest-precedence entry while
// recording whether installation is permitted by that source's policy.
package services

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// CatalogFetcher returns the raw JSON payload (a dict) for a given source.
// Mirrors `CatalogFetcher = Callable[[CatalogSource], dict]`. A nil error means
// success; the returned value is fed to models.LoadCatalogPayload.
type CatalogFetcher func(source models.CatalogSource) (any, error)

// ResolvedBundle mirrors the ResolvedBundle dataclass.
type ResolvedBundle struct {
	Entry  models.CatalogEntry
	Source models.CatalogSource
}

// InstallAllowed mirrors the install_allowed property.
func (r ResolvedBundle) InstallAllowed() bool {
	return r.Source.InstallAllowed()
}

// CatalogStack mirrors the CatalogStack class.
type CatalogStack struct {
	sources  []models.CatalogSource
	fetcher  CatalogFetcher
	payloads map[string]map[string]models.CatalogEntry
}

// NewCatalogStack mirrors CatalogStack.__init__: sources are sorted so the
// highest precedence (lowest priority number) comes first.
func NewCatalogStack(sources []models.CatalogSource, fetcher CatalogFetcher) *CatalogStack {
	sorted := append([]models.CatalogSource{}, sources...)
	// sorted(sources, key=lambda s: (s.priority, s.id))
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority < sorted[j].Priority
		}
		return sorted[i].ID < sorted[j].ID
	})
	return &CatalogStack{
		sources:  sorted,
		fetcher:  fetcher,
		payloads: map[string]map[string]models.CatalogEntry{},
	}
}

// CatalogStackLoad mirrors CatalogStack.load: build a stack from the effective
// source stack. An empty userConfigDir means "no user config" (Python None).
func CatalogStackLoad(projectRoot string, fetcher CatalogFetcher, userConfigDir string) (*CatalogStack, error) {
	sources, err := models.LoadSourceStack(projectRoot, userConfigDir)
	if err != nil {
		return nil, err
	}
	return NewCatalogStack(sources, fetcher), nil
}

// Sources mirrors the sources property (a copy of the sorted stack).
func (s *CatalogStack) Sources() []models.CatalogSource {
	return append([]models.CatalogSource{}, s.sources...)
}

// entriesFor mirrors _entries_for: lazily fetch + parse a source's payload,
// caching the result. Any non-bundler error is surfaced as a chained
// BundlerError; a BundlerError propagates unchanged.
func (s *CatalogStack) entriesFor(source models.CatalogSource) (map[string]models.CatalogEntry, error) {
	if entries, ok := s.payloads[source.ID]; ok {
		return entries, nil
	}
	raw, err := s.fetcher(source)
	if err != nil {
		var be *bundler.BundlerError
		if errors.As(err, &be) {
			return nil, err
		}
		return nil, bundler.NewError(fmt.Sprintf(
			"Failed to load catalog '%s' (%s): %s", source.ID, source.URL, err))
	}
	entries, err := models.LoadCatalogPayload(raw)
	if err != nil {
		return nil, err
	}
	s.payloads[source.ID] = entries
	return entries, nil
}

// Resolve mirrors resolve: return the highest-precedence entry for bundleID.
func (s *CatalogStack) Resolve(bundleID string) (*ResolvedBundle, error) {
	for _, source := range s.sources {
		entries, err := s.entriesFor(source)
		if err != nil {
			return nil, err
		}
		if entry, ok := entries[bundleID]; ok {
			return &ResolvedBundle{Entry: entry.WithProvenance(source), Source: source}, nil
		}
	}
	return nil, bundler.NewError(fmt.Sprintf(
		"Bundle '%s' was not found in any configured catalog.", bundleID))
}

// Search mirrors search: entries matching query (substring over
// id/name/role/tags/description). Each bundle id appears once, resolved at its
// highest-precedence source; results are sorted by bundle id.
func (s *CatalogStack) Search(query string) ([]ResolvedBundle, error) {
	needle := strings.ToLower(strings.TrimSpace(query))
	seen := map[string]ResolvedBundle{}
	for _, source := range s.sources {
		entries, err := s.entriesFor(source)
		if err != nil {
			return nil, err
		}
		for bundleID, entry := range entries {
			if _, ok := seen[bundleID]; ok {
				continue
			}
			if needle != "" && !catalogEntryMatches(entry, needle) {
				continue
			}
			seen[bundleID] = ResolvedBundle{Entry: entry.WithProvenance(source), Source: source}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	result := make([]ResolvedBundle, 0, len(keys))
	for _, k := range keys {
		result = append(result, seen[k])
	}
	return result, nil
}

// catalogEntryMatches mirrors _matches.
func catalogEntryMatches(entry models.CatalogEntry, needle string) bool {
	haystack := strings.ToLower(strings.Join([]string{
		entry.ID,
		entry.Name,
		entry.Role,
		entry.Description,
		strings.Join(entry.Tags, " "),
	}, " "))
	return strings.Contains(haystack, needle)
}
