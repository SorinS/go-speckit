// Package catalogs holds the shared catalog stack config primitives.
//
// Faithful Go port of src/specify_cli/catalogs.py from the Python spec-kit CLI.
//
// Catalog-backed features (integrations, extensions, presets, workflows) use
// the same local config shape and URL validation rules. This package keeps
// those narrow primitives in one place while individual catalog types keep
// their active source resolution, fetch, cache, and domain-specific validation
// behavior.
//
// The Python module is a base class (CatalogStackBase) whose subclasses
// override a handful of ClassVars: ENTRY_CLASS, ERROR_TYPE,
// VALIDATION_ERROR_TYPE and CONFIG_FILENAME. Go has no class inheritance, so
// that override surface is expressed as a struct with configurable error
// constructors (ErrorType / ValidationErrorType, defaulting to errors.New —
// the Python ValueError default) plus a ConfigFilename field. Every concrete
// ENTRY_CLASS in Python is an empty subclass of CatalogEntry, so the base
// fields are the whole story and LoadCatalogConfig returns []CatalogEntry.
//
// Note on YAML: like every other package in this repo, decoding uses raw
// gopkg.in/yaml.v3, which resolves scalars per YAML 1.2. PyYAML's safe_load is
// YAML 1.1 and resolves tokens such as yes/no/on/off to booleans. For the
// common config (true/false and integer priorities) the two agree; unusual
// tokens (e.g. install_allowed: on) may differ. This matches the existing
// workflows/catalog.go port.
package catalogs

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// CatalogEntry represents a single catalog source in a catalog stack.
type CatalogEntry struct {
	URL            string
	Name           string
	Priority       int
	InstallAllowed bool
	Description    string
}

// CatalogStackBase provides ordered catalog-source resolution primitives.
//
// It corresponds to the Python CatalogStackBase. Fetching and schema
// validation stay in each concrete catalog because those formats differ across
// integrations, extensions, presets, and workflows.
type CatalogStackBase struct {
	// ConfigFilename is the catalog config file name (Python CONFIG_FILENAME).
	// It is not consumed by the methods here; concrete catalogs use it to build
	// project/user config paths.
	ConfigFilename string

	// ErrorType constructs the general error (Python ERROR_TYPE, default
	// ValueError). When nil, NewError falls back to errors.New.
	ErrorType func(message string) error

	// ValidationErrorType constructs the validation error (Python
	// VALIDATION_ERROR_TYPE, default ValueError). When nil, NewValidationError
	// falls back to errors.New.
	ValidationErrorType func(message string) error
}

// NewError builds a general error, mirroring Python CatalogStackBase._error.
func (b *CatalogStackBase) NewError(message string) error {
	if b.ErrorType != nil {
		return b.ErrorType(message)
	}
	return errors.New(message)
}

// NewValidationError builds a validation error, mirroring Python
// CatalogStackBase._validation_error.
func (b *CatalogStackBase) NewValidationError(message string) error {
	if b.ValidationErrorType != nil {
		return b.ValidationErrorType(message)
	}
	return errors.New(message)
}

// Entry builds a CatalogEntry, mirroring Python CatalogStackBase._entry.
func (b *CatalogStackBase) Entry(url, name string, priority int, installAllowed bool, description string) CatalogEntry {
	return CatalogEntry{
		URL:            url,
		Name:           name,
		Priority:       priority,
		InstallAllowed: installAllowed,
		Description:    description,
	}
}

// ValidateCatalogURL validates that a catalog URL uses HTTPS, except localhost
// HTTP. It mirrors Python CatalogStackBase._validate_catalog_url and raises the
// general error type on failure.
func (b *CatalogStackBase) ValidateCatalogURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return b.NewError(fmt.Sprintf(
			"Catalog URL must use HTTPS (got %s://). HTTP is only allowed for localhost.",
			scheme))
	}
	// Check hostname, not netloc: netloc is truthy for host-less URLs like
	// "https://:8080" or "https://user@", so the host guarantee this error
	// promises would not actually hold. hostname is None in those cases (#3209).
	if host == "" {
		return b.NewError("Catalog URL must be a valid URL with a host.")
	}
	return nil
}

// parseSchemeHost returns the URL's scheme and lowercased hostname, matching
// Python urlparse (which lowercases both scheme and hostname). On a parse
// failure it returns empty strings, so validation reports the HTTPS error.
func parseSchemeHost(rawurl string) (scheme, host string) {
	u, err := url.Parse(rawurl)
	if err != nil || u == nil {
		return "", ""
	}
	return u.Scheme, strings.ToLower(u.Hostname())
}

// LoadCatalogConfig loads catalog stack configuration from a YAML file. It
// mirrors Python CatalogStackBase._load_catalog_config.
//
// It returns (nil, nil) when the file does not exist (Python None). Existing
// files fail closed when they are malformed, empty, or contain no usable URLs:
// those return (nil, err). On success it returns a non-empty slice sorted by
// ascending priority.
func (b *CatalogStackBase) LoadCatalogConfig(configPath string) ([]CatalogEntry, error) {
	if !pathExists(configPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err))
	}
	var data any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err))
	}
	if data == nil {
		data = map[string]any{}
	}
	dm, ok := asStringMap(data)
	if !ok {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Invalid catalog config %s: expected a YAML mapping at the root", configPath))
	}

	catalogsData := getOr(dm, "catalogs", []any{})
	cl, ok := catalogsData.([]any)
	if !ok {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Invalid catalog config %s: 'catalogs' must be a list, got %s",
			configPath, pyTypeName(catalogsData)))
	}
	if len(cl) == 0 {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Catalog config %s exists but contains no 'catalogs' entries. "+
				"Remove the file to use built-in defaults, or add valid catalog entries.",
			configPath))
	}

	entries := []CatalogEntry{}
	skipped := []int{}
	for idx, item := range cl {
		im, ok := asStringMap(item)
		if !ok {
			return nil, b.NewValidationError(fmt.Sprintf(
				"Invalid catalog config %s: catalog entry at index %d: "+
					"expected a mapping, got %s",
				configPath, idx, pyTypeName(item)))
		}
		urlStr := strings.TrimSpace(pyStr(getOr(im, "url", "")))
		if urlStr == "" {
			skipped = append(skipped, idx)
			continue
		}
		if err := b.ValidateCatalogURL(urlStr); err != nil {
			return nil, b.NewValidationError(fmt.Sprintf(
				"Invalid catalog URL in %s at index %d: %s", configPath, idx, err.Error()))
		}

		rawPriority := getOr(im, "priority", idx+1)
		if _, isBool := rawPriority.(bool); isBool {
			return nil, b.NewValidationError(fmt.Sprintf(
				"Invalid catalog config %s: Invalid priority for catalog '%s': "+
					"expected integer, got %s",
				configPath, pyStr(getOr(im, "name", idx+1)), pyRepr(rawPriority)))
		}
		priority, ok := pyInt(rawPriority)
		if !ok {
			return nil, b.NewValidationError(fmt.Sprintf(
				"Invalid catalog config %s: Invalid priority for catalog '%s': "+
					"expected integer, got %s",
				configPath, pyStr(getOr(im, "name", idx+1)), pyRepr(rawPriority)))
		}

		installAllowed := coerceInstallAllowed(getOr(im, "install_allowed", false))

		name := ""
		if rawName := getOr(im, "name", nil); rawName != nil {
			name = strings.TrimSpace(pyStr(rawName))
		}
		if name == "" {
			name = fmt.Sprintf("catalog-%d", len(entries)+1)
		}

		entries = append(entries, b.Entry(
			urlStr,
			name,
			priority,
			installAllowed,
			pyStr(getOr(im, "description", "")),
		))
	}

	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
	if len(entries) == 0 {
		return nil, b.NewValidationError(fmt.Sprintf(
			"Catalog config %s contains %d entries but none have valid URLs "+
				"(entries at indices %s were skipped). Each catalog entry must have a 'url' field.",
			configPath, len(cl), formatPyIntList(skipped)))
	}
	return entries, nil
}

// ---------------------------------------------------------------------------
// Python-compat helpers
// ---------------------------------------------------------------------------

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// getOr returns m[key] when the key is present (even with a nil/null value),
// otherwise def. This mirrors Python dict.get(key, default), where a present
// null maps to None rather than the default.
func getOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// asStringMap normalizes a YAML-decoded mapping to map[string]any, handling
// both string-keyed and interface-keyed maps a decoder may produce. The second
// result is false for non-mapping values (Python isinstance(v, dict) == False).
func asStringMap(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[pyStr(k)] = val
		}
		return m, true
	default:
		return nil, false
	}
}

// pyStr mirrors Python str(v) for the scalar types produced by a YAML load.
func pyStr(v any) string {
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
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyRepr mirrors Python repr(v) for the scalar types produced by a YAML load.
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + t + "'"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyTypeName mirrors Python type(v).__name__ for YAML-loaded values.
func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case int, int64:
		return "int"
	case float64:
		return "float"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any, map[any]any:
		return "dict"
	default:
		return "object"
	}
}

// pyInt mirrors Python int(v): passthrough for ints, truncation toward zero for
// floats, and base-10 parsing for strings (rejecting decimals, allowing
// surrounding whitespace and underscore digit separators). The second result is
// false when int(v) would raise (Python TypeError/ValueError). Callers guard
// against bool before calling, matching the isinstance(raw, bool) check.
func pyInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(t)
		s = strings.ReplaceAll(s, "_", "")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// pyBool mirrors Python bool(v) truthiness for YAML-loaded values.
func pyBool(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case []any:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	case map[any]any:
		return len(t) != 0
	default:
		return true
	}
}

// coerceInstallAllowed mirrors the install_allowed parsing: strings accept
// "true"/"yes"/"1" (case-insensitive, trimmed); everything else uses bool(v).
func coerceInstallAllowed(v any) bool {
	if s, ok := v.(string); ok {
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "true" || s == "yes" || s == "1"
	}
	return pyBool(v)
}

// formatPyIntList renders a slice of ints the way Python formats a list of ints
// in an f-string, e.g. [] or [0, 2].
func formatPyIntList(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
