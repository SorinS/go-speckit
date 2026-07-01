// Package intstate ports the four integration-state helper modules of the
// Python spec-kit CLI:
//
//   - src/specify_cli/integration_state.py   (this file)
//   - src/specify_cli/integration_runtime.py (runtime.go)
//   - src/specify_cli/integration_scaffold.py (scaffold.go)
//   - src/specify_cli/integration_status.py  (status.go)
//
// This file ports integration_state.py: state helpers for installed AI agent
// integrations. It tracks the on-disk .specify/integration.json state file,
// normalising legacy single-integration metadata and multi-install metadata
// into one shape, and reads/writes that file without raising.
//
// Optional "str | None" values are modelled as *string throughout (nil == None)
// to mirror the Python semantics faithfully. Integration state numbers are
// decoded with json.Number (UseNumber) so the integer-vs-float distinction that
// drives the "schema_too_new" detection is preserved exactly.
package intstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// INTEGRATION_JSON ports the module constant of the same name.
const INTEGRATION_JSON = ".specify/integration.json"

// INTEGRATION_STATE_SCHEMA ports the module constant of the same name.
const INTEGRATION_STATE_SCHEMA = 1

// IntegrationReadError ports the frozen dataclass IntegrationReadError: a
// structured failure from TryReadIntegrationJSON. Callers map Kind to whatever
// surface they need (loud CLI error, silent fallback, etc.).
//
// Kind is one of "decode", "os", "not_object", "schema_too_new".
type IntegrationReadError struct {
	Kind   string
	Detail string
	Schema *int // populated only for kind == "schema_too_new"
}

// _read_integration_json_data → readIntegrationJSONData.
//
// Reads raw integration state without normalising or raising. Returns
// (data, nil) when the JSON object is readable and supported, (nil, nil) when
// the file is absent, and (nil, error) for parse, schema, encoding, or
// filesystem failures.
func readIntegrationJSONData(projectRoot string) (map[string]any, *IntegrationReadError) {
	path := filepath.Join(projectRoot, filepath.FromSlash(INTEGRATION_JSON))
	// Avoid an exists()/is_file() pre-check: it would treat an
	// unreadable-but-present file as missing. Attempt the read directly and
	// distinguish a genuine absence from other errors.
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if fi, statErr := os.Lstat(path); statErr == nil && fi.IsDir() {
			return nil, &IntegrationReadError{
				Kind:   "os",
				Detail: fmt.Sprintf("%s exists but is not a regular file: %s", path, err),
			}
		}
		return nil, &IntegrationReadError{Kind: "os", Detail: err.Error()}
	}
	if !utf8.Valid(raw) {
		// Mirrors Python's UnicodeDecodeError from read_text(encoding="utf-8").
		// The fixed message part is what callers surface; the detail text does
		// not attempt to reproduce CPython's exact codec message.
		return nil, &IntegrationReadError{
			Kind:   "decode",
			Detail: "'utf-8' codec can't decode input: invalid UTF-8",
		}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return nil, &IntegrationReadError{Kind: "decode", Detail: err.Error()}
	}
	// json.loads rejects trailing non-whitespace ("Extra data"); replicate that
	// strictness by ensuring nothing but EOF follows the top-level value.
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, &IntegrationReadError{Kind: "decode", Detail: "Extra data"}
		}
		return nil, &IntegrationReadError{Kind: "decode", Detail: err.Error()}
	}

	m, ok := data.(map[string]any)
	if !ok {
		return nil, &IntegrationReadError{Kind: "not_object", Detail: pyTypeName(data)}
	}
	if num, ok := m["integration_state_schema"].(json.Number); ok && isIntNumber(num) {
		if iv, err := num.Int64(); err == nil && iv > INTEGRATION_STATE_SCHEMA {
			s := int(iv)
			return nil, &IntegrationReadError{Kind: "schema_too_new", Schema: &s}
		}
	}
	return m, nil
}

// TryReadIntegrationJSON ports try_read_integration_json: parse
// .specify/integration.json without raising. Returns (normalized_state, nil) on
// success, (nil, nil) when the file is absent, or (nil, error) for any parse /
// validation failure.
func TryReadIntegrationJSON(projectRoot string) (map[string]any, *IntegrationReadError) {
	data, err := readIntegrationJSONData(projectRoot)
	if data == nil {
		return nil, err
	}
	return NormalizeIntegrationState(data), nil
}

// TryReadIntegrationJSONWithRaw ports try_read_integration_json_with_raw: parse
// integration.json and return normalised plus raw state. Returns
// (normalized, raw, nil) when readable, (nil, nil, nil) when absent, and
// (nil, nil, error) for parse, schema, encoding, or filesystem failures.
func TryReadIntegrationJSONWithRaw(projectRoot string) (map[string]any, map[string]any, *IntegrationReadError) {
	data, err := readIntegrationJSONData(projectRoot)
	if data == nil {
		return nil, nil, err
	}
	return NormalizeIntegrationState(data), data, nil
}

// CleanIntegrationKey ports clean_integration_key: return a stripped
// integration key, or nil for empty/non-string values.
func CleanIntegrationKey(key any) *string {
	s, ok := key.(string)
	if !ok {
		return nil
	}
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

// DedupeIntegrationKeys ports dedupe_integration_keys: return a de-duplicated
// list of non-empty integration keys. Always returns a non-nil slice so it
// serialises as [] rather than null.
func DedupeIntegrationKeys(keys []any) []string {
	seen := map[string]struct{}{}
	deduped := []string{}
	for _, key := range keys {
		clean := CleanIntegrationKey(key)
		if clean == nil {
			continue
		}
		if _, ok := seen[*clean]; ok {
			continue
		}
		seen[*clean] = struct{}{}
		deduped = append(deduped, *clean)
	}
	return deduped
}

// NormalizeIntegrationSettings ports normalize_integration_settings: return
// JSON-safe per-integration runtime settings. Accepts the raw JSON shape
// (map[string]any) as well as the already-normalised shape
// (map[string]map[string]any) that NormalizeIntegrationState stores back into
// state, so a normalize→read-back round-trip preserves settings.
func NormalizeIntegrationSettings(settings any) map[string]map[string]any {
	normalized := map[string]map[string]any{}

	m, ok := toStringKeyedMap(settings)
	if !ok {
		return normalized
	}

	for key, rawValue := range m {
		if strings.TrimSpace(key) == "" {
			continue
		}
		value, ok := toStringKeyedMap(rawValue)
		if !ok {
			continue
		}

		clean := map[string]any{}
		if script, ok := value["script"].(string); ok && strings.TrimSpace(script) != "" {
			clean["script"] = strings.TrimSpace(script)
		}
		if rawOptions, ok := value["raw_options"].(string); ok {
			clean["raw_options"] = rawOptions
		}
		if parsedOptions, ok := toStringKeyedMap(value["parsed_options"]); ok {
			clean["parsed_options"] = parsedOptions
		}
		if sep, ok := value["invoke_separator"].(string); ok && strings.TrimSpace(sep) != "" {
			clean["invoke_separator"] = strings.TrimSpace(sep)
		}

		if len(clean) > 0 {
			normalized[strings.TrimSpace(key)] = clean
		}
	}

	return normalized
}

// _normalized_integration_state_schema → normalizedIntegrationStateSchema.
func normalizedIntegrationStateSchema(value any) int {
	if num, ok := value.(json.Number); ok && isIntNumber(num) {
		if iv, err := num.Int64(); err == nil && iv > INTEGRATION_STATE_SCHEMA {
			return int(iv)
		}
	}
	return INTEGRATION_STATE_SCHEMA
}

// NormalizeIntegrationState ports normalize_integration_state: normalise legacy
// and multi-install integration metadata into one shape.
func NormalizeIntegrationState(data map[string]any) map[string]any {
	legacyKey := CleanIntegrationKey(data["integration"])
	defaultKey := CleanIntegrationKey(data["default_integration"])
	if defaultKey == nil {
		defaultKey = legacyKey
	}

	var installedInput []any
	if isList(data["installed_integrations"]) {
		installedInput = toAnyList(data["installed_integrations"])
	}
	installedKeys := DedupeIntegrationKeys(installedInput)
	if defaultKey == nil && len(installedKeys) > 0 {
		dk := installedKeys[0]
		defaultKey = &dk
	}
	if defaultKey != nil && !containsString(installedKeys, *defaultKey) {
		installedKeys = append([]string{*defaultKey}, installedKeys...)
	}

	settings := NormalizeIntegrationSettings(data["integration_settings"])

	normalized := make(map[string]any, len(data)+4)
	for k, v := range data {
		normalized[k] = v
	}
	normalized["integration_state_schema"] = normalizedIntegrationStateSchema(data["integration_state_schema"])
	if defaultKey != nil {
		normalized["integration"] = *defaultKey
		normalized["default_integration"] = *defaultKey
	} else {
		delete(normalized, "integration")
		delete(normalized, "default_integration")
	}
	normalized["installed_integrations"] = installedKeys

	filteredSettings := map[string]map[string]any{}
	for _, key := range installedKeys {
		if s, ok := settings[key]; ok {
			filteredSettings[key] = s
		}
	}
	normalized["integration_settings"] = filteredSettings
	return normalized
}

// DefaultIntegrationKey ports default_integration_key: return the default
// integration key from normalized state (nil == None).
func DefaultIntegrationKey(state map[string]any) *string {
	value := state["default_integration"]
	if !pyTruthy(value) {
		value = state["integration"]
	}
	return CleanIntegrationKey(value)
}

// InstalledIntegrationKeys ports installed_integration_keys: return installed
// integration keys from normalized state.
func InstalledIntegrationKeys(state map[string]any) []string {
	return DedupeIntegrationKeys(toAnyList(state["installed_integrations"]))
}

// IntegrationSettings ports integration_settings: return normalized
// per-integration settings from state.
func IntegrationSettings(state map[string]any) map[string]map[string]any {
	return NormalizeIntegrationSettings(state["integration_settings"])
}

// IntegrationSetting ports integration_setting: return stored runtime settings
// for key (a copy).
func IntegrationSetting(state map[string]any, key string) map[string]any {
	settings := IntegrationSettings(state)
	out := map[string]any{}
	for k, v := range settings[key] {
		out[k] = v
	}
	return out
}

// WriteIntegrationJSON ports write_integration_json: write
// .specify/integration.json with legacy-compatible state. integrationKey is
// nil == None; installedIntegrations and settings may be nil.
func WriteIntegrationJSON(
	projectRoot string,
	version string,
	integrationKey *string,
	installedIntegrations []string,
	settings map[string]map[string]any,
) error {
	dest := filepath.Join(projectRoot, filepath.FromSlash(INTEGRATION_JSON))
	if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
		return err
	}

	// clean_integration_key(integration_key)
	var key *string
	if integrationKey != nil {
		key = CleanIntegrationKey(*integrationKey)
	}

	installedAny := make([]any, 0, len(installedIntegrations))
	for _, k := range installedIntegrations {
		installedAny = append(installedAny, k)
	}
	installed := DedupeIntegrationKeys(installedAny)
	if key != nil && !containsString(installed, *key) {
		installed = append([]string{*key}, installed...)
	}
	if key == nil && len(installed) > 0 {
		k := installed[0]
		key = &k
	}

	var settingsInput any
	if settings != nil {
		settingsInput = settings
	} else {
		settingsInput = map[string]map[string]any{}
	}
	normalizedSettings := NormalizeIntegrationSettings(settingsInput)
	filtered := map[string]map[string]any{}
	for _, k := range installed {
		if s, ok := normalizedSettings[k]; ok {
			filtered[k] = s
		}
	}

	content := serializeIntegrationJSON(version, installed, filtered, key)
	return os.WriteFile(dest, []byte(content), 0o666)
}

// serializeIntegrationJSON renders the state file exactly like Python's
// json.dumps(data, indent=2) + "\n": fixed top-level field order, per-setting
// field order (script, raw_options, parsed_options, invoke_separator), 2-space
// indent, ": "/",\n" separators, {}/[] for empties, and a trailing newline.
func serializeIntegrationJSON(
	version string,
	installed []string,
	settings map[string]map[string]any,
	key *string,
) string {
	obj := pyObj{
		{"version", version},
		{"integration_state_schema", INTEGRATION_STATE_SCHEMA},
		{"installed_integrations", installed},
		{"integration_settings", buildSettingsObj(installed, settings)},
	}
	if key != nil {
		obj = append(obj,
			pyKV{"integration", *key},
			pyKV{"default_integration", *key},
		)
	}
	var b strings.Builder
	writeJSONValue(&b, obj, 0)
	b.WriteString("\n")
	return b.String()
}

// buildSettingsObj emits the integration_settings object in installed-key order,
// each inner setting in canonical field order.
func buildSettingsObj(installed []string, settings map[string]map[string]any) pyObj {
	obj := pyObj{}
	for _, k := range installed {
		setting, ok := settings[k]
		if !ok {
			continue
		}
		inner := pyObj{}
		if v, ok := setting["script"]; ok {
			inner = append(inner, pyKV{"script", v})
		}
		if v, ok := setting["raw_options"]; ok {
			inner = append(inner, pyKV{"raw_options", v})
		}
		if v, ok := setting["parsed_options"]; ok {
			inner = append(inner, pyKV{"parsed_options", v})
		}
		if v, ok := setting["invoke_separator"]; ok {
			inner = append(inner, pyKV{"invoke_separator", v})
		}
		obj = append(obj, pyKV{k, inner})
	}
	return obj
}

// -- small shared helpers -----------------------------------------------------

func containsString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// isIntNumber reports whether a json.Number is an integer literal (Python int),
// as opposed to a float literal (Python float).
func isIntNumber(n json.Number) bool {
	return !strings.ContainsAny(string(n), ".eE")
}

// isList reports whether v decodes to a JSON list.
func isList(v any) bool {
	switch v.(type) {
	case []any, []string:
		return true
	default:
		return false
	}
}

// toAnyList coerces a decoded list value to []any, or nil when it is not a list.
func toAnyList(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	default:
		return nil
	}
}

// toStringKeyedMap coerces a decoded object value to map[string]any, handling
// both the raw JSON shape and the normalised map[string]map[string]any shape.
func toStringKeyedMap(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case map[string]map[string]any:
		out := make(map[string]any, len(t))
		for k, inner := range t {
			out[k] = inner
		}
		return out, true
	default:
		return nil, false
	}
}

// pyTruthy mimics Python truthiness for the value types produced by a
// UseNumber JSON decode plus the internal []string / map shapes.
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, _ := t.Float64()
		return f != 0
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) != 0
	case []string:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	case map[string]map[string]any:
		return len(t) != 0
	default:
		return true
	}
}

// pyTypeName returns the Python type name for a UseNumber-decoded value, used to
// reproduce the "not_object" error detail.
func pyTypeName(v any) string {
	switch t := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case json.Number:
		if isIntNumber(t) {
			return "int"
		}
		return "float"
	case float64:
		return "float"
	case string:
		return "str"
	case []any, []string:
		return "list"
	case map[string]any, map[string]map[string]any:
		return "dict"
	default:
		return "object"
	}
}

// -- ordered JSON encoding (json.dumps(indent=2) compatible) ------------------

type pyKV struct {
	K string
	V any
}

type pyObj []pyKV

// writeJSONValue renders v into b matching json.dumps(..., indent=2). indent is
// the current nesting level (0 at the top). Object keys given as pyObj keep
// their order; bare map[string]any values (e.g. parsed_options) are emitted in
// sorted-key order for determinism (their original insertion order is lost on
// decode).
func writeJSONValue(b *strings.Builder, v any, indent int) {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(pyJSONString(t))
	case json.Number:
		b.WriteString(string(t))
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(t, 'g', -1, 64))
	case []string:
		arr := make([]any, len(t))
		for i, s := range t {
			arr[i] = s
		}
		writeJSONArray(b, arr, indent)
	case []any:
		writeJSONArray(b, t, indent)
	case pyObj:
		writeJSONObject(b, t, indent)
	case map[string]any:
		writeJSONObject(b, sortedPyObj(t), indent)
	case map[string]map[string]any:
		conv := make(map[string]any, len(t))
		for k, inner := range t {
			conv[k] = inner
		}
		writeJSONObject(b, sortedPyObj(conv), indent)
	default:
		// Fallback for unexpected types: defer to encoding/json (no HTML escape).
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(t)
		b.WriteString(strings.TrimRight(buf.String(), "\n"))
	}
}

func sortedPyObj(m map[string]any) pyObj {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	obj := make(pyObj, 0, len(m))
	for _, k := range keys {
		obj = append(obj, pyKV{k, m[k]})
	}
	return obj
}

func writeJSONObject(b *strings.Builder, obj pyObj, indent int) {
	if len(obj) == 0 {
		b.WriteString("{}")
		return
	}
	b.WriteString("{\n")
	pad := strings.Repeat(" ", (indent+1)*2)
	for i, kv := range obj {
		b.WriteString(pad)
		b.WriteString(pyJSONString(kv.K))
		b.WriteString(": ")
		writeJSONValue(b, kv.V, indent+1)
		if i < len(obj)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat(" ", indent*2))
	b.WriteString("}")
}

func writeJSONArray(b *strings.Builder, arr []any, indent int) {
	if len(arr) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteString("[\n")
	pad := strings.Repeat(" ", (indent+1)*2)
	for i, v := range arr {
		b.WriteString(pad)
		writeJSONValue(b, v, indent+1)
		if i < len(arr)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat(" ", indent*2))
	b.WriteString("]")
}

// pyJSONString encodes s as a JSON string without HTML escaping, following the
// manifest.go precedent (raw UTF-8, no ensure_ascii \uXXXX escaping — which only
// differs from CPython for non-ASCII content that essentially never appears in
// integration state).
func pyJSONString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(buf.String(), "\n")
}
