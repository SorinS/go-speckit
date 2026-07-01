package extensions

import (
	"crypto/sha256"
	"encoding/json"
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

// Catalog URL and cache constants. Port the ExtensionCatalog class attributes.
const (
	DefaultCatalogURL   = "https://raw.githubusercontent.com/github/spec-kit/main/extensions/catalog.json"
	CommunityCatalogURL = "https://raw.githubusercontent.com/github/spec-kit/main/extensions/catalog.community.json"
	catalogCacheSeconds = 3600
	catalogConfigFile   = "extension-catalogs.yml"
)

// ExtensionCatalog manages extension catalog fetching, caching, and searching.
// Ports the Python ExtensionCatalog(CatalogStackBase). It embeds the shared
// catalog-stack primitives, wiring both error constructors to ValidationError
// to match ERROR_TYPE = VALIDATION_ERROR_TYPE = ValidationError.
type ExtensionCatalog struct {
	catalogs.CatalogStackBase

	projectRoot       string
	extensionsDir     string
	cacheDir          string
	cacheFile         string
	cacheMetadataFile string

	nonDefaultCatalogWarningShown bool
}

// NewExtensionCatalog initializes the catalog manager. Ports
// ExtensionCatalog.__init__.
func NewExtensionCatalog(projectRoot string) *ExtensionCatalog {
	extensionsDir := filepath.Join(projectRoot, ".specify", "extensions")
	cacheDir := filepath.Join(extensionsDir, ".cache")
	ec := &ExtensionCatalog{
		projectRoot:       projectRoot,
		extensionsDir:     extensionsDir,
		cacheDir:          cacheDir,
		cacheFile:         filepath.Join(cacheDir, "catalog.json"),
		cacheMetadataFile: filepath.Join(cacheDir, "catalog-metadata.json"),
	}
	ec.ConfigFilename = catalogConfigFile
	ec.ErrorType = newValidationErrorAsError
	ec.ValidationErrorType = newValidationErrorAsError
	return ec
}

// openURL opens a URL with provider-based auth. Ports ExtensionCatalog._open_url.
func (ec *ExtensionCatalog) openURL(rawurl string, timeout int, extraHeaders map[string]string) (*authentication.Response, error) {
	return authentication.OpenURL(rawurl, timeout, extraHeaders, nil)
}

// resolveGithubReleaseAssetAPIURL resolves a GitHub release asset URL to its API
// asset URL. Ports ExtensionCatalog._resolve_github_release_asset_api_url.
func (ec *ExtensionCatalog) resolveGithubReleaseAssetAPIURL(downloadURL string, timeout int) (string, bool) {
	openFn := func(u string, t int) (io.ReadCloser, error) {
		resp, err := ec.openURL(u, t, nil)
		if err != nil {
			return nil, err
		}
		return resp, nil
	}
	return githubhttp.ResolveGithubReleaseAssetAPIURL(
		downloadURL, openFn, timeout, authentication.GithubProviderHosts())
}

// validateCatalogPayload validates a parsed catalog payload's shape. Ports
// ExtensionCatalog._validate_catalog_payload: raises ExtensionError.
func (ec *ExtensionCatalog) validateCatalogPayload(catalogData any, u string) error {
	obj, ok := catalogData.(*OrderedJSON)
	if !ok {
		return NewExtensionError(fmt.Sprintf("Invalid catalog format from %s: expected a JSON object", u))
	}
	if !obj.Has("schema_version") || !obj.Has("extensions") {
		return NewExtensionError(fmt.Sprintf("Invalid catalog format from %s", u))
	}
	extVal, _ := obj.Get("extensions")
	if _, ok := extVal.(*OrderedJSON); !ok {
		return NewExtensionError(fmt.Sprintf("Invalid catalog format from %s: 'extensions' must be a JSON object", u))
	}
	return nil
}

// GetActiveCatalogs returns the ordered list of active catalogs. Ports
// ExtensionCatalog.get_active_catalogs.
func (ec *ExtensionCatalog) GetActiveCatalogs() ([]CatalogEntry, error) {
	// 1. SPECKIT_CATALOG_URL env var replaces all defaults.
	if raw := os.Getenv("SPECKIT_CATALOG_URL"); raw != "" {
		catalogURL := strings.TrimSpace(raw)
		if err := ec.ValidateCatalogURL(catalogURL); err != nil {
			return nil, err
		}
		if catalogURL != DefaultCatalogURL {
			if !ec.nonDefaultCatalogWarningShown {
				fmt.Fprintln(os.Stderr,
					"Warning: Using non-default extension catalog. Only use catalogs from sources you trust.")
				ec.nonDefaultCatalogWarningShown = true
			}
		}
		return []CatalogEntry{
			ec.Entry(catalogURL, "custom", 1, true, "Custom catalog via SPECKIT_CATALOG_URL"),
		}, nil
	}

	// 2. Project-level config.
	projectConfigPath := filepath.Join(ec.projectRoot, ".specify", ec.ConfigFilename)
	cats, err := ec.LoadCatalogConfig(projectConfigPath)
	if err != nil {
		return nil, err
	}
	if cats != nil {
		return cats, nil
	}

	// 3. User-level config.
	home, herr := os.UserHomeDir()
	if herr == nil {
		userConfigPath := filepath.Join(home, ".specify", ec.ConfigFilename)
		cats, err = ec.LoadCatalogConfig(userConfigPath)
		if err != nil {
			return nil, err
		}
		if cats != nil {
			return cats, nil
		}
	}

	// 4. Built-in default stack.
	return []CatalogEntry{
		ec.Entry(DefaultCatalogURL, "default", 1, true, "Built-in catalog of installable extensions"),
		ec.Entry(CommunityCatalogURL, "community", 2, false, "Community-contributed extensions (discovery only)"),
	}, nil
}

// GetCatalogURL returns the primary catalog URL. Ports
// ExtensionCatalog.get_catalog_url.
func (ec *ExtensionCatalog) GetCatalogURL() (string, error) {
	active, err := ec.GetActiveCatalogs()
	if err != nil {
		return "", err
	}
	if len(active) > 0 {
		return active[0].URL, nil
	}
	return DefaultCatalogURL, nil
}

// fetchSingleCatalog fetches a single catalog with per-URL caching. Ports
// ExtensionCatalog._fetch_single_catalog.
func (ec *ExtensionCatalog) fetchSingleCatalog(entry CatalogEntry, forceRefresh bool) (*OrderedJSON, error) {
	var cacheFile, cacheMetaFile string
	isValid := false
	if entry.URL == DefaultCatalogURL {
		cacheFile = ec.cacheFile
		cacheMetaFile = ec.cacheMetadataFile
		isValid = !forceRefresh && ec.IsCacheValid()
	} else {
		urlHash := sha256Hex(entry.URL)[:16]
		cacheFile = filepath.Join(ec.cacheDir, "catalog-"+urlHash+".json")
		cacheMetaFile = filepath.Join(ec.cacheDir, "catalog-"+urlHash+"-metadata.json")
		if !forceRefresh && fileExistsPath(cacheFile) && fileExistsPath(cacheMetaFile) {
			isValid = metadataCacheValid(cacheMetaFile)
		}
	}

	if isValid {
		if data, err := readJSONOrdered(cacheFile); err == nil {
			if err := ec.validateCatalogPayload(data, entry.URL); err == nil {
				return data.(*OrderedJSON), nil
			}
		}
	}

	// Fetch from network.
	catalogData, err := ec.fetchAndParse(entry.URL, 10, false)
	if err != nil {
		return nil, err
	}
	if err := ec.validateCatalogPayload(catalogData, entry.URL); err != nil {
		return nil, err
	}

	// Save to cache (best-effort).
	_ = os.MkdirAll(ec.cacheDir, 0o755)
	_ = os.WriteFile(cacheFile, []byte(encodeJSONPython(catalogData)), 0o644)
	meta := NewOrderedJSON()
	meta.Set("cached_at", isoformatUTCNow())
	meta.Set("catalog_url", entry.URL)
	_ = os.WriteFile(cacheMetaFile, []byte(encodeJSONPython(meta)), 0o644)

	return catalogData.(*OrderedJSON), nil
}

// fetchAndParse fetches a URL and JSON-decodes it into an ordered value. It maps
// network and JSON errors to the ExtensionError messages the Python code raises.
// When legacyJSONMsg is true it uses fetch_catalog's shorter JSON error format.
func (ec *ExtensionCatalog) fetchAndParse(u string, timeout int, legacyJSONMsg bool) (any, error) {
	resp, err := ec.openURL(u, timeout, nil)
	if err != nil {
		return nil, NewExtensionError(fmt.Sprintf("Failed to fetch catalog from %s: %s", u, err))
	}
	defer resp.Close()
	body, err := io.ReadAll(resp)
	if err != nil {
		return nil, NewExtensionError(fmt.Sprintf("Failed to fetch catalog from %s: %s", u, err))
	}
	parsed, err := decodeJSONOrdered(body)
	if err != nil {
		if legacyJSONMsg {
			return nil, NewExtensionError(fmt.Sprintf("Invalid JSON in catalog: %s", err))
		}
		return nil, NewExtensionError(fmt.Sprintf("Invalid JSON in catalog from %s: %s", u, err))
	}
	return parsed, nil
}

// GetMergedExtensions fetches and merges extensions from all active catalogs.
// Ports ExtensionCatalog._get_merged_extensions.
func (ec *ExtensionCatalog) GetMergedExtensions(forceRefresh bool) ([]map[string]any, error) {
	activeCatalogs, err := ec.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}

	merged := map[string]map[string]any{}
	order := []string{}
	anySuccess := false

	for _, catalogEntry := range activeCatalogs {
		catalogData, ferr := ec.fetchSingleCatalog(catalogEntry, forceRefresh)
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "Warning: Could not fetch catalog '%s': %s\n", catalogEntry.Name, extErrMessage(ferr))
			continue
		}
		anySuccess = true

		extsVal, _ := catalogData.Get("extensions")
		exts, _ := extsVal.(*OrderedJSON)
		if exts == nil {
			continue
		}
		for _, extID := range exts.Keys() {
			v, _ := exts.Get(extID)
			extData, ok := v.(*OrderedJSON)
			if !ok {
				continue
			}
			if _, exists := merged[extID]; !exists {
				entry := ojToPlain(extData).(map[string]any)
				entry["id"] = extID
				entry["_catalog_name"] = catalogEntry.Name
				entry["_install_allowed"] = catalogEntry.InstallAllowed
				merged[extID] = entry
				order = append(order, extID)
			}
		}
	}

	if !anySuccess && len(activeCatalogs) > 0 {
		return nil, NewExtensionError("Failed to fetch any extension catalog")
	}

	out := make([]map[string]any, 0, len(order))
	for _, id := range order {
		out = append(out, merged[id])
	}
	return out, nil
}

// IsCacheValid reports whether the default-catalog cache is still valid. Ports
// ExtensionCatalog.is_cache_valid.
func (ec *ExtensionCatalog) IsCacheValid() bool {
	if !fileExistsPath(ec.cacheFile) || !fileExistsPath(ec.cacheMetadataFile) {
		return false
	}
	return metadataCacheValid(ec.cacheMetadataFile)
}

// FetchCatalog fetches the extension catalog from URL or cache. Ports
// ExtensionCatalog.fetch_catalog.
func (ec *ExtensionCatalog) FetchCatalog(forceRefresh bool) (map[string]any, error) {
	catalogURL, err := ec.GetCatalogURL()
	if err != nil {
		return nil, err
	}

	if !forceRefresh && ec.IsCacheValid() {
		if data, rerr := readJSONOrdered(ec.cacheFile); rerr == nil {
			if verr := ec.validateCatalogPayload(data, catalogURL); verr == nil {
				return ojToPlain(data).(map[string]any), nil
			}
		}
	}

	catalogData, err := ec.fetchAndParse(catalogURL, 10, true)
	if err != nil {
		return nil, err
	}
	if verr := ec.validateCatalogPayload(catalogData, catalogURL); verr != nil {
		return nil, verr
	}

	_ = os.MkdirAll(ec.cacheDir, 0o755)
	_ = os.WriteFile(ec.cacheFile, []byte(encodeJSONPython(catalogData)), 0o644)
	meta := NewOrderedJSON()
	meta.Set("cached_at", isoformatUTCNow())
	meta.Set("catalog_url", catalogURL)
	_ = os.WriteFile(ec.cacheMetadataFile, []byte(encodeJSONPython(meta)), 0o644)

	return ojToPlain(catalogData).(map[string]any), nil
}

// Search searches the catalog for extensions across all active catalogs. Ports
// ExtensionCatalog.search.
func (ec *ExtensionCatalog) Search(query, tag, author string, verifiedOnly bool) ([]map[string]any, error) {
	allExtensions, err := ec.GetMergedExtensions(false)
	if err != nil {
		return nil, err
	}

	results := []map[string]any{}
	for _, extData := range allExtensions {
		if verifiedOnly && !pyBool(getOr(extData, "verified", false)) {
			continue
		}
		if author != "" && strings.ToLower(pyStr(getOr(extData, "author", ""))) != strings.ToLower(author) {
			continue
		}
		if tag != "" {
			tags := stringListOf(getOr(extData, "tags", []any{}))
			found := false
			for _, t := range tags {
				if strings.ToLower(t) == strings.ToLower(tag) {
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
				pyStr(getOr(extData, "name", "")),
				pyStr(getOr(extData, "description", "")),
				pyStr(extData["id"]),
			}
			parts = append(parts, stringListOf(getOr(extData, "tags", []any{}))...)
			searchable := strings.ToLower(strings.Join(parts, " "))
			if !strings.Contains(searchable, queryLower) {
				continue
			}
		}
		results = append(results, extData)
	}
	return results, nil
}

// GetExtensionInfo returns detailed info about a specific extension. Ports
// ExtensionCatalog.get_extension_info.
func (ec *ExtensionCatalog) GetExtensionInfo(extensionID string) (map[string]any, error) {
	allExtensions, err := ec.GetMergedExtensions(false)
	if err != nil {
		return nil, err
	}
	for _, extData := range allExtensions {
		if pyStr(extData["id"]) == extensionID {
			return extData, nil
		}
	}
	return nil, nil
}

// DownloadExtension downloads an extension ZIP from the catalog. Ports
// ExtensionCatalog.download_extension. When targetDir is empty the download
// cache directory is used.
func (ec *ExtensionCatalog) DownloadExtension(extensionID, targetDir string) (string, error) {
	extInfo, err := ec.GetExtensionInfo(extensionID)
	if err != nil {
		return "", err
	}
	if extInfo == nil {
		return "", NewExtensionError(fmt.Sprintf("Extension '%s' not found in catalog", extensionID))
	}

	if pyBool(getOr(extInfo, "bundled", nil)) && !pyBool(getOr(extInfo, "download_url", nil)) {
		return "", NewExtensionError(fmt.Sprintf(
			"Extension '%s' is bundled with spec-kit and has no download URL. "+
				"It should be installed from the local package. "+
				"Try reinstalling: %s", extensionID, REINSTALL_COMMAND))
	}

	downloadURL := pyStr(getOr(extInfo, "download_url", ""))
	if !pyBool(getOr(extInfo, "download_url", nil)) {
		return "", NewExtensionError(fmt.Sprintf("Extension '%s' has no download URL", extensionID))
	}

	parsed, _ := url.Parse(downloadURL)
	host := ""
	scheme := ""
	if parsed != nil {
		host = strings.ToLower(parsed.Hostname())
		scheme = parsed.Scheme
	}
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return "", NewExtensionError(fmt.Sprintf("Extension download URL must use HTTPS: %s", downloadURL))
	}

	if targetDir == "" {
		targetDir = filepath.Join(ec.cacheDir, "downloads")
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}

	version := pyStr(getOr(extInfo, "version", "unknown"))
	zipFilename := fmt.Sprintf("%s-%s.zip", extensionID, version)
	zipPath := filepath.Join(targetDir, zipFilename)

	var extraHeaders map[string]string
	if resolved, ok := ec.resolveGithubReleaseAssetAPIURL(downloadURL, 60); ok {
		downloadURL = resolved
		extraHeaders = map[string]string{"Accept": "application/octet-stream"}
	}

	resp, err := ec.openURL(downloadURL, 60, extraHeaders)
	if err != nil {
		return "", NewExtensionError(fmt.Sprintf("Failed to download extension from %s: %s", downloadURL, err))
	}
	zipData, rerr := io.ReadAll(resp)
	resp.Close()
	if rerr != nil {
		return "", NewExtensionError(fmt.Sprintf("Failed to download extension from %s: %s", downloadURL, rerr))
	}

	var expectedSHA *string
	if s, ok := extInfo["sha256"].(string); ok {
		expectedSHA = &s
	}
	if err := sharedinfra.VerifyArchiveSHA256(zipData, expectedSHA, extensionID, func(m string) error { return NewExtensionError(m) }); err != nil {
		return "", err
	}

	if err := os.WriteFile(zipPath, zipData, 0o644); err != nil {
		return "", NewExtensionError(fmt.Sprintf("Failed to save extension ZIP: %s", err))
	}
	return zipPath, nil
}

// ClearCache clears the catalog cache (legacy and per-URL files). Ports
// ExtensionCatalog.clear_cache.
func (ec *ExtensionCatalog) ClearCache() {
	if fileExistsPath(ec.cacheFile) {
		_ = os.Remove(ec.cacheFile)
	}
	if fileExistsPath(ec.cacheMetadataFile) {
		_ = os.Remove(ec.cacheMetadataFile)
	}
	if _, err := os.Stat(ec.cacheDir); err == nil {
		matches, _ := filepath.Glob(filepath.Join(ec.cacheDir, "catalog-*.json"))
		for _, m := range matches {
			if m != ec.cacheFile {
				_ = os.Remove(m)
			}
		}
		metaMatches, _ := filepath.Glob(filepath.Join(ec.cacheDir, "catalog-*-metadata.json"))
		for _, m := range metaMatches {
			_ = os.Remove(m)
		}
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// metadataCacheValid reports whether a cache metadata file's cached_at is within
// the cache duration. Any read/parse failure degrades to false.
func metadataCacheValid(metaFile string) bool {
	raw, err := os.ReadFile(metaFile)
	if err != nil {
		return false
	}
	parsed, err := decodeJSONOrdered(raw)
	if err != nil {
		return false
	}
	obj, ok := parsed.(*OrderedJSON)
	if !ok {
		return false
	}
	cachedAtStr, ok := obj.GetOr("cached_at", "").(string)
	if !ok {
		return false
	}
	cachedAt, ok := parseISOTime(cachedAtStr)
	if !ok {
		return false
	}
	return time.Since(cachedAt).Seconds() < catalogCacheSeconds
}

// parseISOTime parses an ISO-8601 timestamp (aware or naive→UTC), mirroring
// datetime.fromisoformat + the tzinfo-None→UTC normalization.
func parseISOTime(s string) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999",
		"2006-01-02T15:04:05",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// sha256Hex returns the hex-encoded SHA256 of a string's UTF-8 bytes.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum)
}

// numberToNative converts a json.Number to int64 (integral) or float64,
// mirroring Python json.loads' int/float choice; other values pass through.
func numberToNative(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	s := string(n)
	if !strings.ContainsAny(s, ".eE") {
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	if f, err := n.Float64(); err == nil {
		return f
	}
	return s
}

func readJSONOrdered(path string) (any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeJSONOrdered(raw)
}

func fileExistsPath(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ojToPlain converts an ordered JSON value tree into plain Go containers with
// Python-like scalar types (json.Number → int64 or float64).
func ojToPlain(v any) any {
	switch t := v.(type) {
	case *OrderedJSON:
		out := make(map[string]any, t.Len())
		for _, k := range t.keys {
			out[k] = ojToPlain(t.vals[k])
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = ojToPlain(t[i])
		}
		return out
	default:
		return numberToNative(v)
	}
}

// stringListOf extracts a []string from a []any of strings.
func stringListOf(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// extErrMessage returns an error's message string.
func extErrMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
