package presets

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sorins/go-speckit/internal/authentication"
	"github.com/sorins/go-speckit/internal/catalogs"
	"github.com/sorins/go-speckit/internal/githubhttp"
	"github.com/sorins/go-speckit/internal/sharedinfra"
)

// Catalog URLs and cache policy (Python class constants).
const (
	defaultCatalogURL   = "https://raw.githubusercontent.com/github/spec-kit/main/presets/catalog.json"
	communityCatalogURL = "https://raw.githubusercontent.com/github/spec-kit/main/presets/catalog.community.json"
	cacheDurationSecs   = 3600 // 1 hour
)

// PresetCatalog manages preset catalog fetching, caching, and searching across a
// priority-ordered multi-catalog stack. It embeds CatalogStackBase for the
// shared HTTPS URL validation (wired to raise PresetValidationError); catalog
// fetching, caching, and schema validation are preset-specific and live here.
type PresetCatalog struct {
	catalogs.CatalogStackBase

	projectRoot       string
	presetsDir        string
	cacheDir          string
	cacheFile         string
	cacheMetadataFile string

	nonDefaultCatalogWarningShown bool
}

// NewPresetCatalog initializes a preset catalog manager for a project root.
func NewPresetCatalog(projectRoot string) *PresetCatalog {
	presetsDir := filepath.Join(projectRoot, ".specify", "presets")
	cacheDir := filepath.Join(presetsDir, ".cache")
	c := &PresetCatalog{
		projectRoot:       projectRoot,
		presetsDir:        presetsDir,
		cacheDir:          cacheDir,
		cacheFile:         filepath.Join(cacheDir, "catalog.json"),
		cacheMetadataFile: filepath.Join(cacheDir, "catalog-metadata.json"),
	}
	// Wire the embedded base so its ValidateCatalogURL raises the preset
	// validation error type (Python _validate_catalog_url raises
	// PresetValidationError).
	c.ErrorType = func(msg string) error { return newPresetValidationError(msg) }
	c.ValidationErrorType = func(msg string) error { return newPresetValidationError(msg) }
	return c
}

// openURL opens a URL with provider-based auth. Ports PresetCatalog._open_url.
func (c *PresetCatalog) openURL(rawurl string, timeout int, extraHeaders map[string]string) (*authentication.Response, error) {
	return authentication.OpenURL(rawurl, timeout, extraHeaders, nil)
}

// resolveGithubReleaseAssetAPIURL ports
// PresetCatalog._resolve_github_release_asset_api_url.
func (c *PresetCatalog) resolveGithubReleaseAssetAPIURL(downloadURL string, timeout int) (string, bool) {
	openFn := func(u string, t int) (io.ReadCloser, error) {
		return c.openURL(u, t, nil)
	}
	return githubhttp.ResolveGithubReleaseAssetAPIURL(
		downloadURL, openFn, timeout, authentication.GithubProviderHosts())
}

// validateCatalogPayload validates a parsed preset-catalog payload's shape.
// Ports PresetCatalog._validate_catalog_payload (raises PresetError).
func (c *PresetCatalog) validateCatalogPayload(data any, u string) error {
	obj, ok := data.(*orderedObject)
	if !ok {
		return newPresetError(fmt.Sprintf("Invalid preset catalog format from %s: expected a JSON object", u))
	}
	if !obj.Has("schema_version") || !obj.Has("presets") {
		return newPresetError(fmt.Sprintf("Invalid preset catalog format from %s", u))
	}
	if _, ok := obj.GetOr("presets", nil).(*orderedObject); !ok {
		return newPresetError(fmt.Sprintf("Invalid preset catalog format from %s: 'presets' must be a JSON object", u))
	}
	return nil
}

// loadCatalogConfig loads a catalog stack config YAML. Ports
// PresetCatalog._load_catalog_config. Returns (nil, nil) for the Python None
// (missing file / no usable entries) and a *PresetError on malformed input.
func (c *PresetCatalog) loadCatalogConfig(configPath string) ([]PresetCatalogEntry, error) {
	if !pathExists(configPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, newPresetValidationError(fmt.Sprintf("Failed to read catalog config %s: %v", configPath, err))
	}
	doc, err := yamlSafeLoad(raw)
	if err != nil {
		return nil, newPresetValidationError(fmt.Sprintf("Failed to read catalog config %s: %v", configPath, err))
	}
	if doc == nil {
		doc = map[string]any{}
	}
	data, ok := doc.(map[string]any)
	if !ok {
		return nil, newPresetValidationError(fmt.Sprintf(
			"Invalid catalog config %s: expected a mapping at root, got %s", configPath, pyTypeName(doc)))
	}
	catalogsDataRaw, hasCatalogs := data["catalogs"]
	if !hasCatalogs {
		catalogsDataRaw = []any{}
	}
	if !pyBool(catalogsDataRaw) {
		return nil, nil
	}
	catalogsData, ok := catalogsDataRaw.([]any)
	if !ok {
		return nil, newPresetValidationError(fmt.Sprintf(
			"Invalid catalog config: 'catalogs' must be a list, got %s", pyTypeName(catalogsDataRaw)))
	}

	var entries []PresetCatalogEntry
	for idx, itemRaw := range catalogsData {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			return nil, newPresetValidationError(fmt.Sprintf(
				"Invalid catalog entry at index %d: expected a mapping, got %s", idx, pyTypeName(itemRaw)))
		}
		urlStr := strings.TrimSpace(pyStrScalar(getMapOr(item, "url", "")))
		if urlStr == "" {
			continue
		}
		if err := c.ValidateCatalogURL(urlStr); err != nil {
			return nil, err
		}
		rawPriority := getMapOr(item, "priority", idx+1)
		if _, isBool := rawPriority.(bool); isBool {
			return nil, newPresetValidationError(fmt.Sprintf(
				"Invalid priority for catalog '%s': expected integer, got %s",
				pyStrScalar(getMapOr(item, "name", idx+1)), pyRepr(rawPriority)))
		}
		priority, ok := pyIntStrict(rawPriority)
		if !ok {
			return nil, newPresetValidationError(fmt.Sprintf(
				"Invalid priority for catalog '%s': expected integer, got %s",
				pyStrScalar(getMapOr(item, "name", idx+1)), pyRepr(rawPriority)))
		}
		var installAllowed bool
		rawInstall := getMapOr(item, "install_allowed", false)
		if s, ok := rawInstall.(string); ok {
			ls := strings.ToLower(strings.TrimSpace(s))
			installAllowed = ls == "true" || ls == "yes" || ls == "1"
		} else {
			installAllowed = pyBool(rawInstall)
		}
		entries = append(entries, PresetCatalogEntry{
			URL:            urlStr,
			Name:           pyStrScalar(getMapOr(item, "name", fmt.Sprintf("catalog-%d", idx+1))),
			Priority:       priority,
			InstallAllowed: installAllowed,
			Description:    pyStrScalar(getMapOr(item, "description", "")),
		})
	}
	stableSortByPriority(entries)
	if len(entries) == 0 {
		return nil, nil
	}
	return entries, nil
}

// GetActiveCatalogs returns the ordered list of active preset catalogs. Ports
// PresetCatalog.get_active_catalogs.
func (c *PresetCatalog) GetActiveCatalogs() ([]PresetCatalogEntry, error) {
	// 1. SPECKIT_PRESET_CATALOG_URL env var replaces all defaults.
	if envValue := os.Getenv("SPECKIT_PRESET_CATALOG_URL"); envValue != "" {
		catalogURL := strings.TrimSpace(envValue)
		if err := c.ValidateCatalogURL(catalogURL); err != nil {
			return nil, err
		}
		if catalogURL != defaultCatalogURL {
			if !c.nonDefaultCatalogWarningShown {
				fmt.Fprintln(os.Stderr, "Warning: Using non-default preset catalog. "+
					"Only use catalogs from sources you trust.")
				c.nonDefaultCatalogWarningShown = true
			}
		}
		return []PresetCatalogEntry{{
			URL:            catalogURL,
			Name:           "custom",
			Priority:       1,
			InstallAllowed: true,
			Description:    "Custom catalog via SPECKIT_PRESET_CATALOG_URL",
		}}, nil
	}

	// 2. Project-level config overrides all defaults.
	projectConfigPath := filepath.Join(c.projectRoot, ".specify", "preset-catalogs.yml")
	cats, err := c.loadCatalogConfig(projectConfigPath)
	if err != nil {
		return nil, err
	}
	if cats != nil {
		return cats, nil
	}

	// 3. User-level config.
	home, _ := os.UserHomeDir()
	userConfigPath := filepath.Join(home, ".specify", "preset-catalogs.yml")
	cats, err = c.loadCatalogConfig(userConfigPath)
	if err != nil {
		return nil, err
	}
	if cats != nil {
		return cats, nil
	}

	// 4. Built-in default stack.
	return []PresetCatalogEntry{
		{URL: defaultCatalogURL, Name: "default", Priority: 1, InstallAllowed: true, Description: "Built-in catalog of installable presets"},
		{URL: communityCatalogURL, Name: "community", Priority: 2, InstallAllowed: false, Description: "Community-contributed presets (discovery only)"},
	}, nil
}

// GetCatalogURL returns the primary (highest-priority) catalog URL.
func (c *PresetCatalog) GetCatalogURL() string {
	active, err := c.GetActiveCatalogs()
	if err != nil || len(active) == 0 {
		return defaultCatalogURL
	}
	return active[0].URL
}

// getCachePaths ports PresetCatalog._get_cache_paths.
func (c *PresetCatalog) getCachePaths(u string) (cacheFile, cacheMeta string) {
	if u == defaultCatalogURL {
		return c.cacheFile, c.cacheMetadataFile
	}
	urlHash := sha256Hex(u)[:16]
	return filepath.Join(c.cacheDir, "catalog-"+urlHash+".json"),
		filepath.Join(c.cacheDir, "catalog-"+urlHash+"-metadata.json")
}

// cacheValidAt reports whether the metadata file's cached_at is within the cache
// duration. Shared body of _is_url_cache_valid / is_cache_valid.
func cacheValidAt(metadataFile string) bool {
	raw, err := os.ReadFile(metadataFile)
	if err != nil {
		return false
	}
	decoded, err := decodeOrdered(raw)
	if err != nil {
		return false
	}
	obj, ok := decoded.(*orderedObject)
	if !ok {
		return false
	}
	cachedAt, ok := parseISOTime(asString(obj.GetOr("cached_at", "")))
	if !ok {
		return false
	}
	return time.Since(cachedAt).Seconds() < cacheDurationSecs
}

// isURLCacheValid ports PresetCatalog._is_url_cache_valid.
func (c *PresetCatalog) isURLCacheValid(u string) bool {
	cacheFile, metadataFile := c.getCachePaths(u)
	if !pathExists(cacheFile) || !pathExists(metadataFile) {
		return false
	}
	return cacheValidAt(metadataFile)
}

// IsCacheValid ports PresetCatalog.is_cache_valid (primary catalog cache).
func (c *PresetCatalog) IsCacheValid() bool {
	if !pathExists(c.cacheFile) || !pathExists(c.cacheMetadataFile) {
		return false
	}
	return cacheValidAt(c.cacheMetadataFile)
}

// fetchSingleCatalog ports PresetCatalog._fetch_single_catalog.
func (c *PresetCatalog) fetchSingleCatalog(entry PresetCatalogEntry, forceRefresh bool) (*orderedObject, error) {
	cacheFile, metadataFile := c.getCachePaths(entry.URL)

	if !forceRefresh && c.isURLCacheValid(entry.URL) {
		if raw, err := os.ReadFile(cacheFile); err == nil {
			if decoded, err := decodeOrdered(raw); err == nil {
				if obj, ok := decoded.(*orderedObject); ok {
					if verr := c.validateCatalogPayload(obj, entry.URL); verr == nil {
						return obj, nil
					}
				}
			}
		}
		// Any cache read/decode/validation failure falls through to network.
	}

	obj, err := c.fetchAndCache(entry.URL, cacheFile, metadataFile)
	if err != nil {
		if _, ok := asPresetError(err); ok {
			return nil, err
		}
		return nil, newPresetError(fmt.Sprintf("Failed to fetch preset catalog from %s: %v", entry.URL, err))
	}
	return obj, nil
}

// fetchAndCache fetches a catalog over the network, validates, and best-effort
// caches it. A PresetError from validation is returned unwrapped.
func (c *PresetCatalog) fetchAndCache(catalogURL, cacheFile, metadataFile string) (*orderedObject, error) {
	resp, err := c.openURL(catalogURL, 10, nil)
	if err != nil {
		return nil, err
	}
	body, err := readAllClose(resp)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeOrdered(body)
	if err != nil {
		return nil, err
	}
	if verr := c.validateCatalogPayload(decoded, catalogURL); verr != nil {
		return nil, verr
	}
	obj := decoded.(*orderedObject)

	// Best-effort cache write (errors ignored, matching Python's except OSError: pass).
	if err := os.MkdirAll(c.cacheDir, 0o755); err == nil {
		_ = os.WriteFile(cacheFile, pyDump(obj, 2), 0o644)
		metadata := newOrderedObject()
		metadata.Set("cached_at", isoformatUTC(time.Now()))
		metadata.Set("catalog_url", catalogURL)
		_ = os.WriteFile(metadataFile, pyDump(metadata, 2), 0o644)
	}
	return obj, nil
}

// getMergedPacks ports PresetCatalog._get_merged_packs. Higher-priority catalogs
// (lower priority number) win on ID conflicts. Returns an ordered map so the
// iteration order for search results matches Python.
func (c *PresetCatalog) getMergedPacks(forceRefresh bool) (*orderedObject, error) {
	active, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
	merged := newOrderedObject()
	for i := len(active) - 1; i >= 0; i-- {
		entry := active[i]
		data, err := c.fetchSingleCatalog(entry, forceRefresh)
		if err != nil {
			if _, ok := asPresetError(err); ok {
				continue
			}
			continue
		}
		presets, ok := data.GetOr("presets", nil).(*orderedObject)
		if !ok {
			continue
		}
		for _, packID := range presets.Keys() {
			packData, ok := presets.GetOr(packID, nil).(*orderedObject)
			if !ok {
				continue
			}
			withCatalog := deepCopyOrdered(packData).(*orderedObject)
			withCatalog.Set("_catalog_name", entry.Name)
			withCatalog.Set("_install_allowed", entry.InstallAllowed)
			merged.Set(packID, withCatalog)
		}
	}
	return merged, nil
}

// FetchCatalog ports PresetCatalog.fetch_catalog (primary catalog only).
func (c *PresetCatalog) FetchCatalog(forceRefresh bool) (map[string]any, error) {
	catalogURL := c.GetCatalogURL()

	if !forceRefresh && c.IsCacheValid() {
		if raw, err := os.ReadFile(c.cacheMetadataFile); err == nil {
			if decoded, err := decodeOrdered(raw); err == nil {
				if metaObj, ok := decoded.(*orderedObject); ok && asString(metaObj.GetOr("catalog_url", nil)) == catalogURL {
					if craw, err := os.ReadFile(c.cacheFile); err == nil {
						if cdec, err := decodeOrdered(craw); err == nil {
							if cobj, ok := cdec.(*orderedObject); ok {
								if verr := c.validateCatalogPayload(cobj, catalogURL); verr == nil {
									return orderedToPlain(cobj), nil
								}
							}
						}
					}
				}
			}
		}
	}

	obj, err := c.fetchAndCache(catalogURL, c.cacheFile, c.cacheMetadataFile)
	if err != nil {
		if _, ok := asPresetError(err); ok {
			return nil, err
		}
		return nil, newPresetError(fmt.Sprintf("Failed to fetch preset catalog from %s: %v", catalogURL, err))
	}
	return orderedToPlain(obj), nil
}

// Search ports PresetCatalog.search across all active catalogs.
func (c *PresetCatalog) Search(query, tag, author string) []map[string]any {
	packs, err := c.getMergedPacks(false)
	if err != nil {
		return []map[string]any{}
	}
	results := []map[string]any{}
	for _, packID := range packs.Keys() {
		packData := packs.GetOr(packID, nil).(*orderedObject)
		if author != "" && !strings.EqualFold(asString(packData.GetOr("author", "")), author) {
			continue
		}
		if tag != "" {
			found := false
			for _, t := range packTags(packData) {
				if strings.EqualFold(t, tag) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if query != "" {
			queryLower := strings.ToLower(query)
			parts := []string{
				asString(packData.GetOr("name", "")),
				asString(packData.GetOr("description", "")),
				packID,
			}
			parts = append(parts, packTags(packData)...)
			searchable := strings.ToLower(strings.Join(parts, " "))
			if !strings.Contains(searchable, queryLower) {
				continue
			}
		}
		result := deepCopyOrdered(packData).(*orderedObject)
		result.Set("id", packID)
		results = append(results, orderedToPlain(result))
	}
	return results
}

// getPackInfoObj is the internal ordered form of get_pack_info.
func (c *PresetCatalog) getPackInfoObj(packID string) *orderedObject {
	packs, err := c.getMergedPacks(false)
	if err != nil {
		return nil
	}
	pack, ok := packs.GetOr(packID, nil).(*orderedObject)
	if !ok {
		return nil
	}
	result := deepCopyOrdered(pack).(*orderedObject)
	result.Set("id", packID)
	return result
}

// GetPackInfo returns detailed information about a specific preset, or nil if not
// found. Ports PresetCatalog.get_pack_info.
func (c *PresetCatalog) GetPackInfo(packID string) map[string]any {
	obj := c.getPackInfoObj(packID)
	if obj == nil {
		return nil
	}
	return orderedToPlain(obj)
}

// DownloadPack downloads a preset ZIP from the catalog. Ports
// PresetCatalog.download_pack. Returns the path to the downloaded ZIP.
func (c *PresetCatalog) DownloadPack(packID, targetDir string) (string, error) {
	packInfo := c.getPackInfoObj(packID)
	if packInfo == nil {
		return "", newPresetError(fmt.Sprintf("Preset '%s' not found in catalog", packID))
	}

	if pyBool(packInfo.GetOr("bundled", nil)) && !pyBool(packInfo.GetOr("download_url", nil)) {
		return "", newPresetError(fmt.Sprintf(
			"Preset '%s' is bundled with spec-kit and has no download URL. "+
				"It should be installed from the local package. "+
				"Use 'specify preset add %s' to install from the bundled package, "+
				"or reinstall spec-kit if the bundled files are missing: %s",
			packID, packID, reinstallCommand))
	}

	if !pyBool(packInfo.GetOr("_install_allowed", true)) {
		catalogName := asString(packInfo.GetOr("_catalog_name", "unknown"))
		return "", newPresetError(fmt.Sprintf(
			"Preset '%s' is from the '%s' catalog which does not allow installation. "+
				"Use --from with the preset's repository URL instead.", packID, catalogName))
	}

	downloadURL := asString(packInfo.GetOr("download_url", ""))
	if downloadURL == "" {
		return "", newPresetError(fmt.Sprintf("Preset '%s' has no download URL", packID))
	}

	u, _ := url.Parse(downloadURL)
	scheme, host := "", ""
	if u != nil {
		scheme = u.Scheme
		host = strings.ToLower(u.Hostname())
	}
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return "", newPresetError("Preset download URL must use HTTPS: " + downloadURL)
	}

	if targetDir == "" {
		targetDir = filepath.Join(c.cacheDir, "downloads")
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}

	version := asString(packInfo.GetOr("version", "unknown"))
	zipFilename := fmt.Sprintf("%s-%s.zip", packID, version)
	zipPath := filepath.Join(targetDir, zipFilename)

	var extraHeaders map[string]string
	if resolved, ok := c.resolveGithubReleaseAssetAPIURL(downloadURL, 60); ok {
		downloadURL = resolved
		extraHeaders = map[string]string{"Accept": "application/octet-stream"}
	}

	resp, err := c.openURL(downloadURL, 60, extraHeaders)
	if err != nil {
		return "", newPresetError(fmt.Sprintf("Failed to download preset from %s: %v", downloadURL, err))
	}
	zipData, err := readAllClose(resp)
	if err != nil {
		return "", newPresetError(fmt.Sprintf("Failed to download preset from %s: %v", downloadURL, err))
	}

	var sha *string
	if v, ok := packInfo.Get("sha256"); ok {
		if s, ok := v.(string); ok {
			sha = &s
		}
	}
	if err := sharedinfra.VerifyArchiveSHA256(zipData, sha, packID, func(msg string) error {
		return newPresetError(msg)
	}); err != nil {
		return "", err
	}

	if err := os.WriteFile(zipPath, zipData, 0o644); err != nil {
		return "", newPresetError(fmt.Sprintf("Failed to save preset ZIP: %v", err))
	}
	return zipPath, nil
}

// ClearCache removes all catalog cache files, including per-URL hashed caches.
func (c *PresetCatalog) ClearCache() {
	entries, err := os.ReadDir(c.cacheDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), "catalog") {
			_ = os.Remove(filepath.Join(c.cacheDir, e.Name()))
		}
	}
}

// packTags returns a pack's tags as a []string (non-string entries dropped).
func packTags(pack *orderedObject) []string {
	list, ok := pack.GetOr("tags", nil).([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
