// Package catalogconfig ports src/specify_cli/bundler/commands_impl/catalog_config.py —
// persistence for the project-scoped catalog config (.specify/bundle-catalogs.yml).
//
// Only project scope is writable; built-in defaults are never deleted (they can
// be overridden by adding a same-id source). The on-disk shape mirrors
// bundle-catalog.schema.md: {schema_version, catalogs: [{id,url,priority,install_policy}]}.
package catalogconfig

import (
	"fmt"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
	"github.com/sorins/go-speckit/internal/registrar"
)

// configSchemaVersion mirrors CONFIG_SCHEMA_VERSION.
const configSchemaVersion = "1.0"

// builtinIDs mirrors _BUILTIN_IDS.
var builtinIDs = func() map[string]struct{} {
	ids := map[string]struct{}{}
	for _, raw := range models.BUILTIN_DEFAULT_STACK {
		if id, ok := raw["id"].(string); ok {
			ids[id] = struct{}{}
		}
	}
	return ids
}()

// windowsDriveRE mirrors _WINDOWS_DRIVE_RE.
var windowsDriveRE = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// remoteSchemes mirrors _REMOTE_SCHEMES.
var remoteSchemes = map[string]struct{}{
	"http":    {},
	"https":   {},
	"file":    {},
	"builtin": {},
}

// configPath mirrors _config_path.
func configPath(projectRoot string) string {
	return filepath.Join(projectRoot, ".specify", models.CONFIG_FILENAME)
}

// readCfg mirrors _read: return the list of catalog entries (as decoded
// mappings), confining the read to project_root.
func readCfg(projectRoot string) ([]any, error) {
	path, err := lib.EnsureWithin(projectRoot, configPath(projectRoot))
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return []any{}, nil
	}
	data, err := lib.LoadYAML(path)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return []any{}, nil
	}
	if !isMapping(data) {
		return nil, bundler.NewError(fmt.Sprintf(
			"Malformed catalog config at %s: expected a mapping at the top level, got %s.",
			path, pyTypeName(data)))
	}
	schemaVersion, hasSchema := mapGet(data, "schema_version")
	if hasSchema && schemaVersion != nil {
		if firstSegment(strings.TrimSpace(strOf(schemaVersion))) != firstSegment(configSchemaVersion) {
			return nil, bundler.NewError(fmt.Sprintf(
				"Unsupported catalog config schema version '%s' at %s; this Spec Kit "+
					"understands version %s. The file may have been written by a newer "+
					"version or is corrupt.",
				strings.TrimSpace(strOf(schemaVersion)), path, configSchemaVersion))
		}
	}
	catalogsRaw, hasCatalogs := mapGet(data, "catalogs")
	if !hasCatalogs || catalogsRaw == nil {
		return []any{}, nil
	}
	catalogs, ok := catalogsRaw.([]any)
	if !ok {
		return nil, bundler.NewError(fmt.Sprintf(
			"Malformed catalog config at %s: 'catalogs' must be a list, got %s.",
			path, pyTypeName(catalogsRaw)))
	}
	for _, entry := range catalogs {
		if !isMapping(entry) {
			return nil, bundler.NewError(fmt.Sprintf(
				"Malformed catalog config at %s: each catalog entry must be a mapping, got %s.",
				path, pyTypeName(entry)))
		}
	}
	return catalogs, nil
}

// writeCfg mirrors _write.
func writeCfg(projectRoot string, catalogs []any) error {
	payload := registrar.NewOrderedMap()
	payload.Set("schema_version", configSchemaVersion)
	payload.Set("catalogs", catalogs)
	_, err := lib.DumpYAML(configPath(projectRoot), payload, projectRoot)
	return err
}

// slug mirrors _slug.
func slug(value string) string {
	lower := strings.ToLower(value)
	var b strings.Builder
	for _, ch := range lower {
		if isAlnum(ch) {
			b.WriteRune(ch)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func isAlnum(r rune) bool {
	// Python str.isalnum() is Unicode-aware (letters, digits, numeric).
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r)
}

// isLocalPath mirrors _is_local_path.
func isLocalPath(url string) bool {
	if windowsDriveRE.MatchString(url) {
		return true
	}
	scheme := ""
	if parsed, err := neturl.Parse(url); err == nil {
		scheme = strings.ToLower(parsed.Scheme)
	}
	_, remote := remoteSchemes[scheme]
	return !remote
}

// canonicalizeURL mirrors _canonicalize_url.
func canonicalizeURL(url string) string {
	if isLocalPath(url) {
		return resolvePath(expandUser(url))
	}
	return url
}

// deriveID mirrors _derive_id.
func deriveID(url string) string {
	parsed, err := neturl.Parse(url)
	if err != nil {
		parsed = &neturl.URL{}
	}
	if parsed.Host != "" {
		host := parsed.Hostname()
		pathStem := ""
		if parsed.Path != "" {
			pathStem = stem(parsed.Path)
		}
		parts := []string{}
		if s := slug(host); s != "" {
			parts = append(parts, s)
		}
		if s := slug(pathStem); s != "" {
			parts = append(parts, s)
		}
		if len(parts) == 0 {
			return "catalog"
		}
		return strings.Join(parts, "-")
	}
	base := parsed.Path
	if base == "" {
		base = url
	}
	if s := slug(stem(base)); s != "" {
		return s
	}
	return "catalog"
}

// AddSource mirrors add_source. Pass sourceID "" for None (derive from url).
func AddSource(projectRoot, url, policy string, priority int, sourceID string) (models.CatalogSource, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return models.CatalogSource{}, bundler.NewError("A catalog url is required.")
	}
	parsed, err := neturl.Parse(url)
	if err != nil {
		parsed = &neturl.URL{}
	}
	if parsed.Scheme == "" && parsed.Path == "" {
		return models.CatalogSource{}, bundler.NewError(fmt.Sprintf("Invalid catalog url: '%s'.", url))
	}
	// Reject unsupported URL schemes (e.g. ssh://, ftp://) up front so they are
	// never silently canonicalized as local filesystem paths.
	if strings.Contains(url, "://") {
		if _, ok := remoteSchemes[strings.ToLower(parsed.Scheme)]; !ok {
			return models.CatalogSource{}, bundler.NewError(fmt.Sprintf(
				"Unsupported catalog url scheme '%s://' in '%s'. Use http(s)://, "+
					"file://, builtin://, or a local path.", parsed.Scheme, url))
		}
	}

	url = canonicalizeURL(url)
	installPolicy, err := models.ParseInstallPolicy(policy)
	if err != nil {
		return models.CatalogSource{}, err
	}
	resolvedID := sourceID
	if resolvedID == "" {
		resolvedID = deriveID(url)
	}
	resolvedID = strings.TrimSpace(resolvedID)

	catalogs, err := readCfg(projectRoot)
	if err != nil {
		return models.CatalogSource{}, err
	}
	for _, existing := range catalogs {
		id, _ := mapGet(existing, "id")
		u, _ := mapGet(existing, "url")
		if equalsString(id, resolvedID) || equalsString(u, url) {
			return models.CatalogSource{}, bundler.NewError(fmt.Sprintf(
				"Catalog source '%s' (or url) already exists in this project.", resolvedID))
		}
	}

	entry := registrar.NewOrderedMap()
	entry.Set("id", resolvedID)
	entry.Set("url", url)
	entry.Set("priority", priority)
	entry.Set("install_policy", string(installPolicy))
	catalogs = append(catalogs, entry)
	if err := writeCfg(projectRoot, catalogs); err != nil {
		return models.CatalogSource{}, err
	}
	return models.CatalogSourceFromDict(orderedMapToStringMap(entry), models.ScopeProject)
}

// RemoveSource mirrors remove_source.
func RemoveSource(projectRoot, idOrURL string) (string, error) {
	target := strings.TrimSpace(idOrURL)
	if _, ok := builtinIDs[target]; ok {
		return "", bundler.NewError(fmt.Sprintf(
			"'%s' is a built-in default source and cannot be deleted "+
				"(add a same-id source to override it instead).", target))
	}

	catalogs, err := readCfg(projectRoot)
	if err != nil {
		return "", err
	}
	// Prefer an exact id/url match.
	remaining := filterEntries(catalogs, func(c any) bool {
		id, _ := mapGet(c, "id")
		u, _ := mapGet(c, "url")
		return !equalsString(id, target) && !equalsString(u, target)
	})
	if len(remaining) == len(catalogs) {
		// No exact match. Fall back to a canonicalized-url match so
		// `remove ./cat.json` undoes `add ./cat.json` (stored absolute).
		canonical := canonicalizeURL(target)
		if canonical != target {
			remaining = filterEntries(catalogs, func(c any) bool {
				u, _ := mapGet(c, "url")
				return !equalsString(u, canonical)
			})
		}
	}
	if len(remaining) == len(catalogs) {
		return "", bundler.NewError(fmt.Sprintf(
			"No project-scoped catalog source matching '%s' was found.", target))
	}
	if err := writeCfg(projectRoot, remaining); err != nil {
		return "", err
	}
	return target, nil
}

func filterEntries(entries []any, keep func(any) bool) []any {
	out := []any{}
	for _, e := range entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// decoded-value helpers (handle *registrar.OrderedMap and plain maps)
// ---------------------------------------------------------------------------

func isMapping(v any) bool {
	switch v.(type) {
	case *registrar.OrderedMap, map[string]any, map[any]any:
		return true
	}
	return false
}

func mapGet(v any, key string) (any, bool) {
	switch m := v.(type) {
	case *registrar.OrderedMap:
		return m.Get(key)
	case map[string]any:
		val, ok := m[key]
		return val, ok
	case map[any]any:
		val, ok := m[key]
		return val, ok
	}
	return nil, false
}

func orderedMapToStringMap(m *registrar.OrderedMap) map[string]any {
	out := make(map[string]any, m.Len())
	for _, k := range m.Keys() {
		v, _ := m.Get(k)
		out[k] = v
	}
	return out
}

func equalsString(v any, s string) bool {
	str, ok := v.(string)
	return ok && str == s
}

// strOf mirrors Python str(value) for the scalar shapes a YAML decode yields.
func strOf(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", t)
	}
}

// firstSegment mirrors value.split(".")[0].
func firstSegment(v string) string {
	if i := strings.IndexByte(v, '.'); i >= 0 {
		return v[:i]
	}
	return v
}

// pyTypeName mirrors type(value).__name__ for the shapes a YAML decode yields.
func pyTypeName(v any) string {
	switch t := v.(type) {
	case nil:
		return "NoneType"
	case *registrar.OrderedMap, map[string]any, map[any]any:
		return "dict"
	case []any:
		return "list"
	case string:
		return "str"
	case bool:
		return "bool"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "int"
	case float32, float64:
		return "float"
	default:
		_ = t
		return "object"
	}
}

// stem mirrors pathlib.PurePath(p).stem: the final path component without its
// last suffix.
func stem(p string) string {
	base := filepath.Base(filepath.FromSlash(p))
	if base == "/" || base == "." || base == "" {
		return ""
	}
	ext := filepath.Ext(base)
	if ext == base {
		// A leading-dot name like ".gitignore" has no stem-splitting suffix.
		return base
	}
	return strings.TrimSuffix(base, ext)
}

// expandUser mirrors Path(p).expanduser(): expand a leading ~.
func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return p
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

// resolvePath mirrors Path(p).resolve(): absolute + symlink-resolved, falling
// back to a lexically-cleaned absolute path.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}
