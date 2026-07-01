// Package intcatalog is a faithful Go port of
// src/specify_cli/integrations/catalog.py from the Python spec-kit CLI.
//
// It provides:
//
//   - IntegrationCatalogEntry — a single catalog source in the catalog stack.
//   - IntegrationCatalog       — fetches, caches, and searches integration
//     catalogs (built-in + community), with per-URL SHA256-hashed caching and a
//     1-hour TTL.
//   - IntegrationDescriptor    — loads and validates an integration.yml
//     descriptor (see descriptor.go).
//
// The shared catalog-stack config primitives (CatalogEntry / CatalogStackBase in
// src/specify_cli/catalogs.py) are not a standalone Go package, so their config
// loading and URL validation are inlined here, matching the integration-specific
// error types and messages exactly.
//
// The cache files are written byte-faithfully to match Python's
// json.dump(indent=2); see jsonemit.go. The HTTP fetch mirrors
// specify_cli.authentication.http.open_url (unported here) via the package-level
// OpenURL hook, matching the workflows/catalog.go pattern.
package intcatalog

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// HTTP hook
// ---------------------------------------------------------------------------

// CatalogResponse mirrors the parts of the Python open_url response object used
// by the catalog fetch: the response body (Read/Close) plus GetURL() for the
// post-redirect URL re-validation (Python resp.geturl()).
type CatalogResponse interface {
	io.Reader
	io.Closer
	GetURL() string
}

// OpenURL is the authenticated HTTP fetch hook, wired by the CLI to the
// authentication package's open_url (unported here). It corresponds to
// specify_cli.authentication.http.open_url(url, timeout=10). When nil, catalog
// fetching behaves as if the request failed.
var OpenURL func(url string, timeout int) (CatalogResponse, error)

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// IntegrationCatalogError is the base error for catalog operations
// (Python IntegrationCatalogError).
type IntegrationCatalogError struct{ Message string }

func (e *IntegrationCatalogError) Error() string         { return e.Message }
func (e *IntegrationCatalogError) isIntegrationCatalog() {}

// IntegrationValidationError is a validation error for catalog config or catalog
// management operations (Python IntegrationValidationError, an
// IntegrationCatalogError subclass).
type IntegrationValidationError struct{ Message string }

func (e *IntegrationValidationError) Error() string            { return e.Message }
func (e *IntegrationValidationError) isIntegrationCatalog()    {}
func (e *IntegrationValidationError) isIntegrationValidation() {}

// isIntegrationCatalogError reports whether err is an IntegrationCatalogError or
// one of its subclasses (IntegrationValidationError), mirroring Python's
// isinstance(err, IntegrationCatalogError).
func isIntegrationCatalogError(err error) bool {
	var m interface{ isIntegrationCatalog() }
	return errors.As(err, &m)
}

// ---------------------------------------------------------------------------
// IntegrationCatalogEntry
// ---------------------------------------------------------------------------

// IntegrationCatalogEntry represents a single catalog source in the catalog
// stack (Python IntegrationCatalogEntry / CatalogEntry).
type IntegrationCatalogEntry struct {
	URL            string
	Name           string
	Priority       int
	InstallAllowed bool
	Description    string
}

// ---------------------------------------------------------------------------
// IntegrationCatalog
// ---------------------------------------------------------------------------

const (
	defaultCatalogURL   = "https://raw.githubusercontent.com/github/spec-kit/main/integrations/catalog.json"
	communityCatalogURL = "https://raw.githubusercontent.com/github/spec-kit/main/integrations/catalog.community.json"
	cacheDuration       = 3600 // 1 hour, seconds
	configFilename      = "integration-catalogs.yml"
)

// IntegrationCatalog manages integration catalog fetching, caching, and
// searching (Python IntegrationCatalog).
type IntegrationCatalog struct {
	ProjectRoot string
	CacheDir    string

	// nonDefaultCatalogWarningShown mirrors the Python instance attribute of the
	// same name: the non-default-catalog warning is printed at most once per
	// IntegrationCatalog instance.
	nonDefaultCatalogWarningShown bool
}

// NewIntegrationCatalog constructs a catalog rooted at projectRoot.
func NewIntegrationCatalog(projectRoot string) *IntegrationCatalog {
	return &IntegrationCatalog{
		ProjectRoot: projectRoot,
		CacheDir:    filepath.Join(projectRoot, ".specify", "integrations", ".cache"),
	}
}

// validateCatalogURL validates that a catalog URL uses HTTPS, except localhost
// HTTP. It raises the base *IntegrationCatalogError (Python cls._error), matching
// _validate_catalog_url in catalogs.py.
func validateCatalogURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return &IntegrationCatalogError{Message: fmt.Sprintf(
			"Catalog URL must use HTTPS (got %s://). HTTP is only allowed for localhost.", scheme)}
	}
	if host == "" {
		return &IntegrationCatalogError{Message: "Catalog URL must be a valid URL with a host."}
	}
	return nil
}

func parseSchemeHost(rawurl string) (scheme, host string) {
	u, err := url.Parse(rawurl)
	if err != nil || u == nil {
		return "", ""
	}
	return u.Scheme, u.Hostname()
}

// GetActiveCatalogs returns the ordered list of active integration catalogs.
//
// Resolution:
//  1. SPECKIT_INTEGRATION_CATALOG_URL env var
//  2. Project .specify/integration-catalogs.yml
//  3. User ~/.specify/integration-catalogs.yml
//  4. Built-in defaults (built-in + community)
func (c *IntegrationCatalog) GetActiveCatalogs() ([]IntegrationCatalogEntry, error) {
	envValue := strings.TrimSpace(os.Getenv("SPECKIT_INTEGRATION_CATALOG_URL"))
	if envValue != "" {
		if err := validateCatalogURL(envValue); err != nil {
			return nil, err
		}
		if envValue != defaultCatalogURL {
			if !c.nonDefaultCatalogWarningShown {
				fmt.Fprintln(os.Stderr, "Warning: Using non-default integration catalog. "+
					"Only use catalogs from sources you trust.")
				c.nonDefaultCatalogWarningShown = true
			}
		}
		return []IntegrationCatalogEntry{{
			URL:            envValue,
			Name:           "custom",
			Priority:       1,
			InstallAllowed: true,
			Description:    "Custom catalog via SPECKIT_INTEGRATION_CATALOG_URL",
		}}, nil
	}

	projectCfg := filepath.Join(c.ProjectRoot, ".specify", configFilename)
	catalogs, err := c.loadCatalogConfig(projectCfg)
	if err != nil {
		return nil, err
	}
	if catalogs != nil {
		return catalogs, nil
	}

	if home, herr := os.UserHomeDir(); herr == nil {
		userCfg := filepath.Join(home, ".specify", configFilename)
		catalogs, err = c.loadCatalogConfig(userCfg)
		if err != nil {
			return nil, err
		}
		if catalogs != nil {
			return catalogs, nil
		}
	}

	return []IntegrationCatalogEntry{
		{
			URL:            defaultCatalogURL,
			Name:           "default",
			Priority:       1,
			InstallAllowed: true,
			Description:    "Built-in catalog of installable integrations",
		},
		{
			URL:            communityCatalogURL,
			Name:           "community",
			Priority:       2,
			InstallAllowed: false,
			Description:    "Community-contributed integrations (discovery only)",
		},
	}, nil
}

// loadCatalogConfig loads catalog stack configuration from a YAML file, ported
// from CatalogStackBase._load_catalog_config in catalogs.py.
//
// It returns (nil, nil) when the file does not exist (Python None → fall through
// to the next source). Existing files fail closed (as *IntegrationValidationError)
// when malformed, empty, or containing no usable URLs.
func (c *IntegrationCatalog) loadCatalogConfig(configPath string) ([]IntegrationCatalogEntry, error) {
	if !pathExists(configPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err)}
	}
	dataAny, err := yamlSafeLoad(raw)
	if err != nil {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err)}
	}
	if dataAny == nil {
		dataAny = newOrderedObject()
	}
	data, ok := dataAny.(*orderedObject)
	if !ok {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Invalid catalog config %s: expected a YAML mapping at the root", configPath)}
	}

	catalogsData, has := data.Get("catalogs")
	if !has {
		catalogsData = []any{}
	}
	catalogsList, ok := catalogsData.([]any)
	if !ok {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Invalid catalog config %s: 'catalogs' must be a list, got %s",
			configPath, pyTypeName(catalogsData))}
	}
	if len(catalogsList) == 0 {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Catalog config %s exists but contains no 'catalogs' entries. "+
				"Remove the file to use built-in defaults, or add valid catalog entries.",
			configPath)}
	}

	var entries []IntegrationCatalogEntry
	var skipped []int
	for idx, item := range catalogsList {
		im, ok := item.(*orderedObject)
		if !ok {
			return nil, &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog config %s: catalog entry at index %d: expected a mapping, got %s",
				configPath, idx, pyTypeName(item))}
		}
		urlStr := strings.TrimSpace(pyStrGet(im, "url", ""))
		if urlStr == "" {
			skipped = append(skipped, idx)
			continue
		}
		if err := validateCatalogURL(urlStr); err != nil {
			return nil, &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog URL in %s at index %d: %s", configPath, idx, err)}
		}

		var rawPriority any = idx + 1
		if v, has := im.Get("priority"); has {
			rawPriority = v
		}
		if _, isBool := rawPriority.(bool); isBool {
			return nil, &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog config %s: Invalid priority for catalog '%s': expected integer, got %s",
				configPath, nameForPriorityError(im, idx), pyRepr(rawPriority))}
		}
		priority, ok := pyInt(rawPriority)
		if !ok {
			return nil, &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog config %s: Invalid priority for catalog '%s': expected integer, got %s",
				configPath, nameForPriorityError(im, idx), pyRepr(rawPriority))}
		}

		var installAllowed bool
		if v, has := im.Get("install_allowed"); has {
			installAllowed = coerceInstallAllowed(v)
		} else {
			installAllowed = false
		}

		name := ""
		if rawName, has := im.Get("name"); has && rawName != nil {
			name = strings.TrimSpace(pyStr(rawName))
		}
		if name == "" {
			name = fmt.Sprintf("catalog-%d", len(entries)+1)
		}

		description := ""
		if v, has := im.Get("description"); has {
			description = pyStr(v)
		}

		entries = append(entries, IntegrationCatalogEntry{
			URL:            urlStr,
			Name:           name,
			Priority:       priority,
			InstallAllowed: installAllowed,
			Description:    description,
		})
	}

	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
	if len(entries) == 0 {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Catalog config %s contains %d entries but none have valid URLs "+
				"(entries at indices %s were skipped). Each catalog entry must have a 'url' field.",
			configPath, len(catalogsList), pyIntListRepr(skipped))}
	}
	return entries, nil
}

// nameForPriorityError mirrors item.get('name', idx + 1) as interpolated in the
// invalid-priority error message (a missing name defaults to the int idx+1).
func nameForPriorityError(im *orderedObject, idx int) string {
	if v, has := im.Get("name"); has {
		return pyStr(v)
	}
	return fmt.Sprintf("%d", idx+1)
}

// pyStrGet mirrors str(item.get(key, def)).strip()'s inner str(item.get(key, def))
// where def is a string: it returns str(v) when key is present, else def.
func pyStrGet(o *orderedObject, key, def string) string {
	if v, has := o.Get(key); has {
		return pyStr(v)
	}
	return def
}

// pyIntListRepr renders a list of ints the way Python's f"{list}" does, e.g.
// "[0, 2]".
func pyIntListRepr(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprintf("%d", x)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// ---------------------------------------------------------------------------
// Fetching
// ---------------------------------------------------------------------------

func (c *IntegrationCatalog) cachePaths(u string) (cacheFile, cacheMeta string) {
	sum := sha256Hex16(u)
	return filepath.Join(c.CacheDir, "catalog-"+sum+".json"),
		filepath.Join(c.CacheDir, "catalog-"+sum+"-metadata.json")
}

// fetchSingleCatalog fetches one catalog, with per-URL caching.
func (c *IntegrationCatalog) fetchSingleCatalog(entry IntegrationCatalogEntry, forceRefresh bool) (*orderedObject, error) {
	cacheFile, cacheMeta := c.cachePaths(entry.URL)

	if !forceRefresh && pathExists(cacheFile) && pathExists(cacheMeta) {
		if data, ok := c.readValidCache(cacheFile, cacheMeta); ok {
			return data, nil
		}
	}

	var catalogData *orderedObject
	var fetchErr error
	if OpenURL == nil {
		fetchErr = errors.New("HTTP support is not available")
	} else {
		resp, err := OpenURL(entry.URL, 10)
		if err != nil {
			fetchErr = err
		} else {
			var readErr error
			var body []byte
			func() {
				defer resp.Close()
				finalURL := resp.GetURL()
				if finalURL != entry.URL {
					if verr := validateCatalogURL(finalURL); verr != nil {
						// _validate_catalog_url raises the base error, which is
						// not caught by the URLError/JSONDecodeError handlers.
						fetchErr = verr
						return
					}
				}
				body, readErr = io.ReadAll(resp)
			}()
			if fetchErr != nil {
				return nil, fetchErr
			}
			if readErr != nil {
				fetchErr = readErr
			} else {
				v, derr := decodeOrdered(body)
				if derr != nil {
					return nil, &IntegrationCatalogError{Message: fmt.Sprintf(
						"Invalid JSON in catalog from %s: %s", entry.URL, derr)}
				}
				obj, isObj := v.(*orderedObject)
				if !isObj {
					return nil, &IntegrationCatalogError{Message: fmt.Sprintf(
						"Invalid catalog format from %s: expected a JSON object", entry.URL)}
				}
				if !obj.Has("schema_version") || !obj.Has("integrations") {
					return nil, &IntegrationCatalogError{Message: fmt.Sprintf(
						"Invalid catalog format from %s", entry.URL)}
				}
				integrations, _ := obj.Get("integrations")
				if _, ok := integrations.(*orderedObject); !ok {
					return nil, &IntegrationCatalogError{Message: fmt.Sprintf(
						"Invalid catalog format from %s: 'integrations' must be a JSON object", entry.URL)}
				}
				catalogData = obj
			}
		}
	}

	if fetchErr != nil {
		return nil, &IntegrationCatalogError{Message: fmt.Sprintf(
			"Failed to fetch catalog from %s: %s", entry.URL, fetchErr)}
	}

	// Cache is best-effort; proceed with fetched data on any filesystem error.
	if err := os.MkdirAll(c.CacheDir, 0o755); err == nil {
		_ = os.WriteFile(cacheFile, pyDump(catalogData, 2), 0o644)
		meta := newOrderedObject()
		meta.Set("cached_at", isoformatUTC(time.Now()))
		meta.Set("catalog_url", entry.URL)
		_ = os.WriteFile(cacheMeta, pyDump(meta, 2), 0o644)
	}
	return catalogData, nil
}

// readValidCache returns the cached catalog when the metadata is present, parses,
// and is within the TTL. On any error (invalid cache or stale metadata) it best-
// effort deletes both cache files and reports not-usable, mirroring the Python
// except branch that unlinks and refetches.
func (c *IntegrationCatalog) readValidCache(cacheFile, cacheMeta string) (*orderedObject, bool) {
	metaBytes, err := os.ReadFile(cacheMeta)
	if err != nil {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	metaV, err := decodeOrdered(metaBytes)
	if err != nil {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	metaObj, ok := metaV.(*orderedObject)
	if !ok {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	cachedAtV, _ := metaObj.Get("cached_at")
	cachedAt, ok := parseISOTime(asString(cachedAtV))
	if !ok {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	age := time.Now().UTC().Sub(cachedAt).Seconds()
	if age >= cacheDuration {
		return nil, false
	}
	dataBytes, err := os.ReadFile(cacheFile)
	if err != nil {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	v, err := decodeOrdered(dataBytes)
	if err != nil {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	obj, ok := v.(*orderedObject)
	if !ok {
		c.deleteCachePair(cacheFile, cacheMeta)
		return nil, false
	}
	return obj, true
}

func (c *IntegrationCatalog) deleteCachePair(cacheFile, cacheMeta string) {
	_ = os.Remove(cacheFile)
	_ = os.Remove(cacheMeta)
}

// getMergedIntegrations fetches and merges integrations from all active
// catalogs. Catalogs are processed in the order returned by GetActiveCatalogs;
// on conflicts the first catalog wins. Each entry is annotated with
// _catalog_name and _install_allowed.
func (c *IntegrationCatalog) getMergedIntegrations(forceRefresh bool) ([]*orderedObject, error) {
	active, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
	merged := newOrderedObject() // id -> *orderedObject
	anySuccess := false

	for _, entry := range active {
		data, ferr := c.fetchSingleCatalog(entry, forceRefresh)
		if ferr != nil {
			if isIntegrationCatalogError(ferr) {
				fmt.Fprintf(os.Stderr, "Warning: Could not fetch catalog '%s': %s\n", entry.Name, ferr)
				continue
			}
			return nil, ferr
		}
		anySuccess = true

		integrationsV, _ := data.Get("integrations")
		integrations, ok := integrationsV.(*orderedObject)
		if !ok {
			continue
		}
		for _, integID := range integrations.Keys() {
			integV, _ := integrations.Get(integID)
			integData, ok := integV.(*orderedObject)
			if !ok {
				continue
			}
			if merged.Has(integID) {
				continue
			}
			entryObj := newOrderedObject()
			for _, k := range integData.Keys() {
				v, _ := integData.Get(k)
				entryObj.Set(k, v)
			}
			entryObj.Set("id", integID)
			entryObj.Set("_catalog_name", entry.Name)
			entryObj.Set("_install_allowed", entry.InstallAllowed)
			merged.Set(integID, entryObj)
		}
	}

	if !anySuccess && len(active) > 0 {
		return nil, &IntegrationCatalogError{Message: "Failed to fetch any integration catalog"}
	}

	out := make([]*orderedObject, 0, len(merged.Keys()))
	for _, id := range merged.Keys() {
		v, _ := merged.Get(id)
		out = append(out, v.(*orderedObject))
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Search / info
// ---------------------------------------------------------------------------

// Search searches catalogs for integrations matching the given filters. An empty
// query/tag/author disables that filter (Python None/"" are both falsy).
func (c *IntegrationCatalog) Search(query, tag, author string) ([]map[string]any, error) {
	merged, err := c.getMergedIntegrations(false)
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	for _, item := range merged {
		authorVal := searchAuthorString(item)
		if author != "" && strings.ToLower(authorVal) != strings.ToLower(author) {
			continue
		}
		if tag != "" {
			if !searchHasTag(item, tag) {
				continue
			}
		}
		if query != "" {
			if !strings.Contains(searchHaystack(item), strings.ToLower(query)) {
				continue
			}
		}
		results = append(results, orderedToMap(item))
	}
	return results, nil
}

// searchAuthorString mirrors: author_val = item.get("author", ""); if not str,
// str(author_val) if author_val is not None else "".
func searchAuthorString(item *orderedObject) string {
	v, has := item.Get("author")
	if !has {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return pyStr(v)
}

func searchTagsList(item *orderedObject) []string {
	raw, _ := item.Get("tags")
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, t := range arr {
		if s, ok := t.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func searchHasTag(item *orderedObject, tag string) bool {
	want := strings.ToLower(tag)
	for _, t := range searchTagsList(item) {
		if strings.ToLower(t) == want {
			return true
		}
	}
	return false
}

// searchHaystack mirrors the joined, lowercased name/description/id + string
// tags used for the free-text query filter.
func searchHaystack(item *orderedObject) string {
	parts := []string{
		truthyStr(item, "name"),
		truthyStr(item, "description"),
		truthyStr(item, "id"),
	}
	parts = append(parts, searchTagsList(item)...)
	return strings.ToLower(strings.Join(parts, " "))
}

// truthyStr mirrors str(item.get(key, "")) if item.get(key, "") else "".
func truthyStr(item *orderedObject, key string) string {
	v, _ := item.Get(key)
	if !pyBool(v) {
		return ""
	}
	return pyStr(v)
}

// GetIntegrationInfo returns catalog metadata for a single integration, or nil.
func (c *IntegrationCatalog) GetIntegrationInfo(integrationID string) (map[string]any, error) {
	merged, err := c.getMergedIntegrations(false)
	if err != nil {
		return nil, err
	}
	for _, item := range merged {
		idV, _ := item.Get("id")
		if asString(idV) == integrationID {
			return orderedToMap(item), nil
		}
	}
	return nil, nil
}

// ---------------------------------------------------------------------------
// Cache management
// ---------------------------------------------------------------------------

// ClearCache removes all cached catalog files.
func (c *IntegrationCatalog) ClearCache() {
	if !pathExists(c.CacheDir) {
		return
	}
	for _, pattern := range []string{"catalog-*.json", "catalog-*-metadata.json"} {
		matches, _ := filepath.Glob(filepath.Join(c.CacheDir, pattern))
		for _, f := range matches {
			_ = os.Remove(f)
		}
	}
}

// ---------------------------------------------------------------------------
// Catalog-source management
// ---------------------------------------------------------------------------

// GetCatalogConfigs returns the active catalog stack as a list of maps suitable
// for CLI rendering.
func (c *IntegrationCatalog) GetCatalogConfigs() ([]map[string]any, error) {
	entries, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
	return entriesToMaps(entries), nil
}

// GetProjectCatalogConfigs returns removable project-level catalog config
// entries, or nil when none are configured.
func (c *IntegrationCatalog) GetProjectCatalogConfigs() ([]map[string]any, error) {
	configPath := filepath.Join(c.ProjectRoot, ".specify", configFilename)
	entries, err := c.loadCatalogConfig(configPath)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, nil
	}
	return entriesToMaps(entries), nil
}

func entriesToMaps(entries []IntegrationCatalogEntry) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"name":            e.Name,
			"url":             e.URL,
			"priority":        e.Priority,
			"install_allowed": e.InstallAllowed,
			"description":     e.Description,
		})
	}
	return out
}
