// Workflow and step catalog — discovery, install, and management.
//
// Faithful Go port of src/specify_cli/workflows/catalog.py from the Python
// spec-kit CLI. It provides:
//
//   - WorkflowRegistry / StepRegistry — tracking of installed workflows and
//     custom step types in JSON registry files under .specify/workflows/.
//   - WorkflowCatalog / StepCatalog — multi-catalog stack resolution
//     (env var → project → user → built-in), SHA256-hashed per-URL caching
//     with a 1-hour TTL, and search across all configured catalog sources.
//   - WorkflowCatalogEntry / StepCatalogEntry — a single catalog source.
//   - WorkflowCatalogError / WorkflowValidationError and the Step* mirror.
//
// The registry JSON files are written byte-faithfully to match Python's
// json.dump(indent=2): insertion-ordered object keys, ensure_ascii-style
// \uXXXX escaping of non-ASCII, no escaping of <>&, and no trailing newline.
// See pyDump below.
//
// The HTTP fetch used by WorkflowCatalog / StepCatalog mirrors
// specify_cli.authentication.http.open_url, which is not ported in this
// package; it is injected via the package-level OpenURL hook so this package
// stays free of a hard dependency on the (unported) authentication layer.
package workflows

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// HTTP hook
// ---------------------------------------------------------------------------

// CatalogResponse mirrors the parts of the Python open_url response object used
// by the catalog fetch: the response body (Read/Close) plus GetURL() for the
// post-redirect URL re-validation.
type CatalogResponse interface {
	io.Reader
	io.Closer
	// GetURL returns the final URL after any redirects (Python resp.geturl()).
	GetURL() string
}

// OpenURL is the authenticated HTTP fetch hook, wired by the CLI to the
// authentication package's open_url (unported here). It corresponds to
// specify_cli.authentication.http.open_url(url, timeout=30). When nil, catalog
// fetching behaves as if the request failed (falling back to cache, then
// raising a *WorkflowCatalogError / *StepCatalogError).
var OpenURL func(url string, timeout int) (CatalogResponse, error)

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// WorkflowCatalogError is the base error for workflow catalog operations
// (Python WorkflowCatalogError).
type WorkflowCatalogError struct{ Message string }

func (e *WorkflowCatalogError) Error() string      { return e.Message }
func (e *WorkflowCatalogError) isWorkflowCatalog() {}

// WorkflowValidationError is a validation error for catalog config or workflow
// data (Python WorkflowValidationError, a WorkflowCatalogError subclass).
type WorkflowValidationError struct{ Message string }

func (e *WorkflowValidationError) Error() string         { return e.Message }
func (e *WorkflowValidationError) isWorkflowCatalog()    {}
func (e *WorkflowValidationError) isWorkflowValidation() {}

// isWorkflowCatalogError reports whether err is a WorkflowCatalogError or one of
// its subclasses (WorkflowValidationError), mirroring Python's
// isinstance(err, WorkflowCatalogError).
func isWorkflowCatalogError(err error) bool {
	var m interface{ isWorkflowCatalog() }
	return errors.As(err, &m)
}

// StepCatalogError is the base error for step catalog operations
// (Python StepCatalogError).
type StepCatalogError struct{ Message string }

func (e *StepCatalogError) Error() string  { return e.Message }
func (e *StepCatalogError) isStepCatalog() {}

// StepValidationError is a validation error for step catalog config or step
// data (Python StepValidationError, a StepCatalogError subclass).
type StepValidationError struct{ Message string }

func (e *StepValidationError) Error() string     { return e.Message }
func (e *StepValidationError) isStepCatalog()    {}
func (e *StepValidationError) isStepValidation() {}

func isStepCatalogError(err error) bool {
	var m interface{ isStepCatalog() }
	return errors.As(err, &m)
}

// ---------------------------------------------------------------------------
// Ordered JSON model
// ---------------------------------------------------------------------------

// orderedObject is an insertion-ordered JSON object. It preserves key order on
// decode (json.load) and re-encode (json.dump), which is required for the
// byte-faithful round-trip of the registry files.
type orderedObject struct {
	keys   []string
	values map[string]any
}

func newOrderedObject() *orderedObject {
	return &orderedObject{values: map[string]any{}}
}

func (o *orderedObject) Get(k string) (any, bool) {
	v, ok := o.values[k]
	return v, ok
}

func (o *orderedObject) Has(k string) bool {
	_, ok := o.values[k]
	return ok
}

func (o *orderedObject) Set(k string, v any) {
	if _, ok := o.values[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.values[k] = v
}

func (o *orderedObject) Delete(k string) bool {
	if _, ok := o.values[k]; !ok {
		return false
	}
	delete(o.values, k)
	for i, kk := range o.keys {
		if kk == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
	return true
}

func (o *orderedObject) Keys() []string { return o.keys }

// decodeOrdered decodes JSON preserving object key order. Objects become
// *orderedObject, arrays []any, and scalars string/bool/nil/json.Number. It
// rejects trailing data, mirroring json.load's whole-document requirement.
func decodeOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrderedValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid JSON: trailing data")
	}
	return v, nil
}

func decodeOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			obj := newOrderedObject()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				obj.Set(key, val)
			}
			if _, err := dec.Token(); err != nil { // consume '}'
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				val, err := decodeOrderedValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil { // consume ']'
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

// Field is a single ordered key/value pair used to supply registry metadata in
// a caller-controlled order. It is the order-preserving Go analogue of the
// Python dict literal passed to WorkflowRegistry.add / StepRegistry.add: because
// the resulting registry JSON must be byte-faithful, and the install commands
// construct metadata in a deliberate (non-alphabetical) key order — e.g.
// name, version, description, source — callers pass a []Field so that order is
// preserved on write rather than lost through a Go map.
type Field struct {
	Key   string
	Value any
}

// fieldsToOrdered converts caller-supplied metadata fields into an
// *orderedObject, deep-copying values so later caller mutation cannot affect the
// stored registry data (mirroring the copy.deepcopy in Python StepRegistry.add).
// A duplicate key keeps its first position but takes the last value.
func fieldsToOrdered(fields []Field) *orderedObject {
	o := newOrderedObject()
	for _, f := range fields {
		o.Set(f.Key, deepCopyValue(f.Value))
	}
	return o
}

// orderedToMap converts an *orderedObject tree back into plain Go maps/slices
// for return to callers that only read the data.
func orderedToMap(o *orderedObject) map[string]any {
	m := make(map[string]any, len(o.keys))
	for _, k := range o.keys {
		m[k] = orderedToGo(o.values[k])
	}
	return m
}

func orderedToGo(v any) any {
	switch t := v.(type) {
	case *orderedObject:
		return orderedToMap(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = orderedToGo(e)
		}
		return out
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// Python-faithful JSON dump
// ---------------------------------------------------------------------------

// pyDump serializes v the way Python's json.dump does: ensure_ascii escaping of
// non-ASCII to \uXXXX, no escaping of <>&, and no trailing newline. With
// indent > 0 it pretty-prints (item separator ",", key separator ": "); with
// indent == 0 it emits a single line with Python's default separators
// (", " and ": ").
func pyDump(v any, indent int) []byte {
	var buf bytes.Buffer
	pyEncode(&buf, v, indent, 0)
	return buf.Bytes()
}

func pyPad(buf *bytes.Buffer, indent, level int) {
	if indent > 0 {
		buf.WriteByte('\n')
		for i := 0; i < indent*level; i++ {
			buf.WriteByte(' ')
		}
	}
}

func pyEncode(buf *bytes.Buffer, v any, indent, level int) {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case string:
		pyEncodeString(buf, t)
	case json.Number:
		buf.WriteString(string(t))
	case int:
		buf.WriteString(strconv.Itoa(t))
	case int64:
		buf.WriteString(strconv.FormatInt(t, 10))
	case float64:
		buf.WriteString(pyFloatRepr(t))
	case *orderedObject:
		pyEncodeObject(buf, t.keys, func(k string) any { v, _ := t.Get(k); return v }, indent, level)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pyEncodeObject(buf, keys, func(k string) any { return t[k] }, indent, level)
	case []any:
		pyEncodeArray(buf, t, indent, level)
	default:
		b, _ := json.Marshal(t)
		buf.Write(b)
	}
}

func pyEncodeObject(buf *bytes.Buffer, keys []string, get func(string) any, indent, level int) {
	if len(keys) == 0 {
		buf.WriteString("{}")
		return
	}
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			if indent > 0 {
				buf.WriteByte(',')
			} else {
				buf.WriteString(", ")
			}
		}
		pyPad(buf, indent, level+1)
		pyEncodeString(buf, k)
		buf.WriteString(": ")
		pyEncode(buf, get(k), indent, level+1)
	}
	pyPad(buf, indent, level)
	buf.WriteByte('}')
}

func pyEncodeArray(buf *bytes.Buffer, arr []any, indent, level int) {
	if len(arr) == 0 {
		buf.WriteString("[]")
		return
	}
	buf.WriteByte('[')
	for i, e := range arr {
		if i > 0 {
			if indent > 0 {
				buf.WriteByte(',')
			} else {
				buf.WriteString(", ")
			}
		}
		pyPad(buf, indent, level+1)
		pyEncode(buf, e, indent, level+1)
	}
	pyPad(buf, indent, level)
	buf.WriteByte(']')
}

// pyEncodeString writes s as a JSON string using Python's ensure_ascii=True
// escaping: short escapes for \" \\ \b \f \n \r \t, \u00xx for other control
// chars, and \uXXXX (with surrogate pairs) for all non-ASCII. It does NOT
// escape <, >, or & (unlike Go's default encoder).
func pyEncodeString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		default:
			if r < 0x20 || r > 0x7e {
				if r > 0xffff {
					r -= 0x10000
					hi := 0xd800 + (r >> 10)
					lo := 0xdc00 + (r & 0x3ff)
					fmt.Fprintf(buf, `\u%04x\u%04x`, hi, lo)
				} else {
					fmt.Fprintf(buf, `\u%04x`, r)
				}
			} else {
				buf.WriteRune(r)
			}
		}
	}
	buf.WriteByte('"')
}

// pyFloatRepr formats a float the way Python's repr / json.dump does: the
// shortest round-tripping decimal, using fixed notation unless the decimal
// exponent is < -4 or >= 16 (CPython's threshold), integral floats keeping a
// trailing ".0", and the special Infinity/-Infinity/NaN literals allowed by
// json.dump's default allow_nan.
func pyFloatRepr(f float64) string {
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}

	// Normalized shortest scientific form, e.g. "1.7197632005e+09".
	s := strconv.FormatFloat(f, 'e', -1, 64)
	neg := ""
	if s[0] == '-' {
		neg = "-"
		s = s[1:]
	}
	eIdx := strings.IndexByte(s, 'e')
	mant := s[:eIdx]
	exp, _ := strconv.Atoi(s[eIdx+1:])
	digits := strings.Replace(mant, ".", "", 1)

	if exp < -4 || exp >= 16 {
		esign := "+"
		ea := exp
		if exp < 0 {
			esign = "-"
			ea = -exp
		}
		return fmt.Sprintf("%s%se%s%02d", neg, mant, esign, ea)
	}

	if exp >= 0 {
		if exp+1 >= len(digits) {
			intPart := digits + strings.Repeat("0", exp+1-len(digits))
			return neg + intPart + ".0"
		}
		return neg + digits[:exp+1] + "." + digits[exp+1:]
	}
	return neg + "0." + strings.Repeat("0", -exp-1) + digits
}

// ---------------------------------------------------------------------------
// Python-compat scalar helpers
// ---------------------------------------------------------------------------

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
		return pyFloatRepr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// asPyStr returns str(v) when v is present, or def when v is nil (the Python
// str(item.get(key, def)) idiom where def is already a string).
func asPyStr(v any, def string) string {
	if v == nil {
		return def
	}
	return pyStr(v)
}

// asString returns v as a string when it already is one, else "".
func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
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
	case map[string]any:
		return "dict"
	default:
		return "object"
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
		return pyFloatRepr(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyInt mirrors Python int(v): passthrough for ints, truncation for floats,
// 0/1 for bool, and base-10 parsing for strings (rejecting decimals). The
// second result is false when int(v) would raise (Python TypeError/ValueError).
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
	default:
		return true
	}
}

// isFalsy mirrors Python's `if not v` for YAML-loaded values.
func isFalsy(v any) bool { return !pyBool(v) }

// coerceInstallAllowed mirrors the install_allowed parsing: strings accept
// "true"/"yes"/"1" (case-insensitive, trimmed); everything else uses bool(v).
func coerceInstallAllowed(v any) bool {
	if s, ok := v.(string); ok {
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "true" || s == "yes" || s == "1"
	}
	return pyBool(v)
}

// asStringMap normalizes a YAML-decoded mapping to map[string]any, handling
// both string-keyed and interface-keyed maps that a YAML decoder may produce.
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

// toFloat parses a numeric value (number or numeric string) as float64.
func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// isoformatUTC mirrors datetime.now(timezone.utc).isoformat(): a UTC timestamp
// with 6-digit microseconds (omitted only when zero) and a +00:00 offset.
func isoformatUTC(t time.Time) string {
	t = t.UTC()
	base := t.Format("2006-01-02T15:04:05")
	micro := t.Nanosecond() / 1000
	if micro != 0 {
		base += fmt.Sprintf(".%06d", micro)
	}
	return base + "+00:00"
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isSymlink(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink != 0
}

func deepCopyValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, vv := range t {
			m[k] = deepCopyValue(vv)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, e := range t {
			s[i] = deepCopyValue(e)
		}
		return s
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// WorkflowRegistry
// ---------------------------------------------------------------------------

const (
	workflowRegistryFile          = "workflow-registry.json"
	workflowRegistrySchemaVersion = "1.0"
)

// WorkflowRegistry manages the registry of installed workflows, tracked in
// .specify/workflows/workflow-registry.json. Ported from Python WorkflowRegistry.
type WorkflowRegistry struct {
	ProjectRoot  string
	WorkflowsDir string
	RegistryPath string
	Data         *orderedObject
}

// NewWorkflowRegistry constructs a registry rooted at projectRoot and loads the
// existing registry file (or a default when missing/corrupted).
func NewWorkflowRegistry(projectRoot string) *WorkflowRegistry {
	workflowsDir := filepath.Join(projectRoot, ".specify", "workflows")
	r := &WorkflowRegistry{
		ProjectRoot:  projectRoot,
		WorkflowsDir: workflowsDir,
		RegistryPath: filepath.Join(workflowsDir, workflowRegistryFile),
	}
	r.Data = r.load()
	return r
}

func newDefaultWorkflowRegistry() *orderedObject {
	d := newOrderedObject()
	d.Set("schema_version", workflowRegistrySchemaVersion)
	d.Set("workflows", newOrderedObject())
	return d
}

func (r *WorkflowRegistry) load() *orderedObject {
	if pathExists(r.RegistryPath) {
		if data, err := os.ReadFile(r.RegistryPath); err == nil {
			if v, err := decodeOrdered(data); err == nil {
				if obj, ok := v.(*orderedObject); ok {
					return obj
				}
			}
		}
	}
	return newDefaultWorkflowRegistry()
}

// workflows returns the "workflows" sub-object, creating it if absent.
func (r *WorkflowRegistry) workflows() *orderedObject {
	if v, ok := r.Data.Get("workflows"); ok {
		if o, ok := v.(*orderedObject); ok {
			return o
		}
	}
	o := newOrderedObject()
	r.Data.Set("workflows", o)
	return o
}

// Save persists the registry to disk, matching json.dump(indent=2).
func (r *WorkflowRegistry) Save() error {
	if err := os.MkdirAll(r.WorkflowsDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.RegistryPath, pyDump(r.Data, 2), 0o644)
}

// Add adds or updates an installed workflow entry and persists the registry.
// metadata is supplied as ordered []Field so the written JSON matches Python's
// insertion-ordered dict byte-for-byte.
func (r *WorkflowRegistry) Add(workflowID string, metadata []Field) error {
	wf := r.workflows()
	var existingInstalledAt any
	if ev, ok := wf.Get(workflowID); ok {
		if eo, ok := ev.(*orderedObject); ok {
			if iv, ok := eo.Get("installed_at"); ok {
				existingInstalledAt = iv
			}
		}
	}
	meta := fieldsToOrdered(metadata)
	if existingInstalledAt != nil {
		meta.Set("installed_at", existingInstalledAt)
	} else {
		meta.Set("installed_at", isoformatUTC(time.Now()))
	}
	meta.Set("updated_at", isoformatUTC(time.Now()))
	wf.Set(workflowID, meta)
	return r.Save()
}

// Remove removes an installed workflow entry, returning true when it existed.
func (r *WorkflowRegistry) Remove(workflowID string) (bool, error) {
	wf := r.workflows()
	if wf.Has(workflowID) {
		wf.Delete(workflowID)
		return true, r.Save()
	}
	return false, nil
}

// Get returns the metadata for an installed workflow, or nil when absent.
func (r *WorkflowRegistry) Get(workflowID string) map[string]any {
	wf := r.workflows()
	if v, ok := wf.Get(workflowID); ok {
		if o, ok := v.(*orderedObject); ok {
			return orderedToMap(o)
		}
	}
	return nil
}

// List returns all installed workflows keyed by ID.
func (r *WorkflowRegistry) List() map[string]map[string]any {
	wf := r.workflows()
	out := make(map[string]map[string]any, len(wf.keys))
	for _, k := range wf.Keys() {
		v, _ := wf.Get(k)
		if o, ok := v.(*orderedObject); ok {
			out[k] = orderedToMap(o)
		} else {
			out[k] = map[string]any{}
		}
	}
	return out
}

// IsInstalled reports whether a workflow is installed.
func (r *WorkflowRegistry) IsInstalled(workflowID string) bool {
	return r.workflows().Has(workflowID)
}

// ---------------------------------------------------------------------------
// WorkflowCatalogEntry
// ---------------------------------------------------------------------------

// WorkflowCatalogEntry represents a single catalog source in the catalog stack.
type WorkflowCatalogEntry struct {
	URL            string
	Name           string
	Priority       int
	InstallAllowed bool
	Description    string
}

// ---------------------------------------------------------------------------
// WorkflowCatalog
// ---------------------------------------------------------------------------

const (
	workflowDefaultCatalogURL   = "https://raw.githubusercontent.com/github/spec-kit/main/workflows/catalog.json"
	workflowCommunityCatalogURL = "https://raw.githubusercontent.com/github/spec-kit/main/workflows/catalog.community.json"
	catalogCacheDuration        = 3600 // 1 hour, seconds
)

// WorkflowCatalog manages workflow catalog fetching, caching, and searching.
// Ported from Python WorkflowCatalog.
type WorkflowCatalog struct {
	ProjectRoot  string
	WorkflowsDir string
	CacheDir     string
}

// NewWorkflowCatalog constructs a catalog rooted at projectRoot.
func NewWorkflowCatalog(projectRoot string) *WorkflowCatalog {
	workflowsDir := filepath.Join(projectRoot, ".specify", "workflows")
	return &WorkflowCatalog{
		ProjectRoot:  projectRoot,
		WorkflowsDir: workflowsDir,
		CacheDir:     filepath.Join(workflowsDir, ".cache"),
	}
}

func validateWorkflowCatalogURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocal) {
		return &WorkflowValidationError{Message: fmt.Sprintf(
			"Catalog URL must use HTTPS (got %s://). HTTP is only allowed for localhost.", scheme)}
	}
	if host == "" {
		return &WorkflowValidationError{Message: "Catalog URL must be a valid URL with a host."}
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

// loadWorkflowCatalogConfig loads catalog stack config from a YAML file. It
// returns (nil, nil) to signal "fall through to the next source" (Python None),
// (entries, nil) on success, and (nil, err) on validation failure.
func (c *WorkflowCatalog) loadCatalogConfig(configPath string) ([]WorkflowCatalogEntry, error) {
	if !pathExists(configPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, &WorkflowValidationError{Message: fmt.Sprintf("Failed to read catalog config %s: %s", configPath, err)}
	}
	var data any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, &WorkflowValidationError{Message: fmt.Sprintf("Failed to read catalog config %s: %s", configPath, err)}
	}
	if data == nil {
		data = map[string]any{}
	}
	dm, ok := asStringMap(data)
	if !ok {
		return nil, &WorkflowValidationError{Message: fmt.Sprintf(
			"Invalid catalog config: expected a mapping, got %s", pyTypeName(data))}
	}
	catalogsData := dm["catalogs"]
	if isFalsy(catalogsData) {
		return nil, nil
	}
	cl, ok := catalogsData.([]any)
	if !ok {
		return nil, &WorkflowValidationError{Message: fmt.Sprintf(
			"Invalid catalog config: 'catalogs' must be a list, got %s", pyTypeName(catalogsData))}
	}
	var entries []WorkflowCatalogEntry
	for idx, item := range cl {
		im, ok := asStringMap(item)
		if !ok {
			return nil, &WorkflowValidationError{Message: fmt.Sprintf(
				"Invalid catalog entry at index %d: expected a mapping, got %s", idx, pyTypeName(item))}
		}
		urlStr := strings.TrimSpace(asPyStr(im["url"], ""))
		if urlStr == "" {
			continue
		}
		if err := validateWorkflowCatalogURL(urlStr); err != nil {
			return nil, err
		}
		priority := idx + 1
		if pv, has := im["priority"]; has {
			n, ok := pyInt(pv)
			if !ok {
				return nil, &WorkflowValidationError{Message: fmt.Sprintf(
					"Invalid priority for catalog '%s': expected integer, got %s",
					catalogNameForError(im, idx), pyRepr(pv))}
			}
			priority = n
		}
		entries = append(entries, WorkflowCatalogEntry{
			URL:            urlStr,
			Name:           asPyStr(im["name"], fmt.Sprintf("catalog-%d", idx+1)),
			Priority:       priority,
			InstallAllowed: coerceInstallAllowed(im["install_allowed"]),
			Description:    asPyStr(im["description"], ""),
		})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
	if len(entries) == 0 {
		return nil, &WorkflowValidationError{Message: fmt.Sprintf(
			"Catalog config %s contains %d entries but none have valid URLs.", configPath, len(cl))}
	}
	return entries, nil
}

// catalogNameForError mirrors item.get('name', idx + 1) as interpolated in the
// invalid-priority error message.
func catalogNameForError(im map[string]any, idx int) string {
	if v, ok := im["name"]; ok {
		return pyStr(v)
	}
	return strconv.Itoa(idx + 1)
}

// GetActiveCatalogs returns the ordered list of active catalogs.
func (c *WorkflowCatalog) GetActiveCatalogs() ([]WorkflowCatalogEntry, error) {
	envURL := strings.TrimSpace(os.Getenv("SPECKIT_WORKFLOW_CATALOG_URL"))
	if envURL != "" {
		if err := validateWorkflowCatalogURL(envURL); err != nil {
			return nil, err
		}
		return []WorkflowCatalogEntry{{
			URL: envURL, Name: "env-override", Priority: 1, InstallAllowed: true,
			Description: "From SPECKIT_WORKFLOW_CATALOG_URL",
		}}, nil
	}

	projectConfig := filepath.Join(c.ProjectRoot, ".specify", "workflow-catalogs.yml")
	pe, err := c.loadCatalogConfig(projectConfig)
	if err != nil {
		return nil, err
	}
	if pe != nil {
		return pe, nil
	}

	if home, herr := os.UserHomeDir(); herr == nil {
		userConfig := filepath.Join(home, ".specify", "workflow-catalogs.yml")
		ue, err := c.loadCatalogConfig(userConfig)
		if err != nil {
			return nil, err
		}
		if ue != nil {
			return ue, nil
		}
	}

	return []WorkflowCatalogEntry{
		{URL: workflowDefaultCatalogURL, Name: "default", Priority: 1, InstallAllowed: true,
			Description: "Official workflows"},
		{URL: workflowCommunityCatalogURL, Name: "community", Priority: 2, InstallAllowed: false,
			Description: "Community-contributed workflows (discovery only)"},
	}, nil
}

func (c *WorkflowCatalog) getCachePaths(u string) (cacheFile, metaFile string) {
	sum := sha256.Sum256([]byte(u))
	h := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(c.CacheDir, "workflow-catalog-"+h+".json"),
		filepath.Join(c.CacheDir, "workflow-catalog-"+h+"-meta.json")
}

func (c *WorkflowCatalog) isURLCacheValid(u string) bool {
	_, metaFile := c.getCachePaths(u)
	if !pathExists(metaFile) {
		return false
	}
	b, err := os.ReadFile(metaFile)
	if err != nil {
		return false
	}
	var meta map[string]any
	if err := json.Unmarshal(b, &meta); err != nil {
		return false
	}
	fetchedAt, _ := toFloat(meta["fetched_at"])
	now := float64(time.Now().UnixNano()) / 1e9
	return (now - fetchedAt) < catalogCacheDuration
}

func metaCacheBytes(u string) []byte {
	m := newOrderedObject()
	m.Set("url", u)
	m.Set("fetched_at", float64(time.Now().UnixNano())/1e9)
	return pyDump(m, 0)
}

func (c *WorkflowCatalog) fetchSingleCatalog(entry WorkflowCatalogEntry, forceRefresh bool) (*orderedObject, error) {
	cacheFile, metaFile := c.getCachePaths(entry.URL)

	if !forceRefresh && c.isURLCacheValid(entry.URL) {
		if b, err := os.ReadFile(cacheFile); err == nil {
			if v, err := decodeOrdered(b); err == nil {
				if o, ok := v.(*orderedObject); ok {
					return o, nil
				}
			}
		}
	}

	if err := validateWorkflowFetchURL(entry.URL); err != nil {
		return nil, err
	}

	var data *orderedObject
	var fetchErr error
	if OpenURL == nil {
		fetchErr = errors.New("HTTP support is not available")
	} else {
		resp, err := OpenURL(entry.URL, 30)
		if err != nil {
			fetchErr = err
		} else {
			func() {
				defer resp.Close()
				if err := validateWorkflowFetchURL(resp.GetURL()); err != nil {
					fetchErr = err
					return
				}
				b, err := io.ReadAll(resp)
				if err != nil {
					fetchErr = err
					return
				}
				v, err := decodeOrdered(b)
				if err != nil {
					fetchErr = err
					return
				}
				if o, ok := v.(*orderedObject); ok {
					data = o
				}
				// A non-object decode leaves data nil and fetchErr nil, handled below.
			}()
		}
	}

	if fetchErr != nil {
		if b, err := os.ReadFile(cacheFile); err == nil {
			if v, err := decodeOrdered(b); err == nil {
				if o, ok := v.(*orderedObject); ok {
					return o, nil
				}
			}
		}
		return nil, &WorkflowCatalogError{Message: fmt.Sprintf(
			"Failed to fetch catalog from %s: %v", entry.URL, fetchErr)}
	}

	if data == nil {
		return nil, &WorkflowCatalogError{Message: fmt.Sprintf(
			"Catalog from %s is not a valid JSON object.", entry.URL)}
	}

	if err := os.MkdirAll(c.CacheDir, 0o755); err == nil {
		_ = os.WriteFile(cacheFile, pyDump(data, 2), 0o644)
		_ = os.WriteFile(metaFile, metaCacheBytes(entry.URL), 0o644)
	}

	return data, nil
}

func validateWorkflowFetchURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocal) {
		return &WorkflowCatalogError{Message: "Refusing to fetch catalog from non-HTTPS URL: " + rawurl}
	}
	if host == "" {
		return &WorkflowCatalogError{Message: "Refusing to fetch catalog from URL with no hostname: " + rawurl}
	}
	return nil
}

// getMergedWorkflows merges workflows from all active catalogs (lower priority
// number wins). Insertion order across the reversed merge is preserved.
func (c *WorkflowCatalog) getMergedWorkflows(forceRefresh bool) (*orderedObject, error) {
	catalogs, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
	merged := newOrderedObject()
	fetchErrors := 0

	for i := len(catalogs) - 1; i >= 0; i-- {
		entry := catalogs[i]
		data, err := c.fetchSingleCatalog(entry, forceRefresh)
		if err != nil {
			if isWorkflowCatalogError(err) {
				fetchErrors++
				continue
			}
			return nil, err
		}
		wfVal, _ := data.Get("workflows")
		switch w := wfVal.(type) {
		case *orderedObject:
			for _, id := range w.Keys() {
				v, _ := w.Get(id)
				wo, ok := v.(*orderedObject)
				if !ok {
					continue
				}
				wo.Set("_catalog_name", entry.Name)
				wo.Set("_install_allowed", entry.InstallAllowed)
				merged.Set(id, wo)
			}
		case []any:
			for _, v := range w {
				wo, ok := v.(*orderedObject)
				if !ok {
					continue
				}
				idv, _ := wo.Get("id")
				id := asString(idv)
				if id != "" {
					wo.Set("_catalog_name", entry.Name)
					wo.Set("_install_allowed", entry.InstallAllowed)
					merged.Set(id, wo)
				}
			}
		}
	}
	if fetchErrors == len(catalogs) && len(catalogs) > 0 {
		return nil, &WorkflowCatalogError{Message: "All configured catalogs failed to fetch."}
	}
	return merged, nil
}

// Search searches workflows across all configured catalogs. Empty query/tag
// disable that filter (Python None).
func (c *WorkflowCatalog) Search(query, tag string) ([]map[string]any, error) {
	merged, err := c.getMergedWorkflows(false)
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	for _, id := range merged.Keys() {
		v, _ := merged.Get(id)
		wf := v.(*orderedObject)
		if !wf.Has("id") {
			wf.Set("id", id)
		}
		if query != "" {
			q := strings.ToLower(query)
			searchable := strings.ToLower(strings.Join([]string{
				asString(getOrNil(wf, "name")),
				asString(getOrNil(wf, "description")),
				asString(getOrNil(wf, "id")),
			}, " "))
			if !strings.Contains(searchable, q) {
				continue
			}
		}
		if tag != "" {
			if !hasTag(wf, tag) {
				continue
			}
		}
		results = append(results, orderedToMap(wf))
	}
	return results, nil
}

func getOrNil(o *orderedObject, key string) any {
	v, _ := o.Get(key)
	return v
}

func hasTag(o *orderedObject, tag string) bool {
	raw, _ := o.Get("tags")
	arr, ok := raw.([]any)
	if !ok {
		return false
	}
	want := strings.ToLower(tag)
	for _, t := range arr {
		if s, ok := t.(string); ok && strings.ToLower(s) == want {
			return true
		}
	}
	return false
}

// GetWorkflowInfo returns details for a specific workflow, or nil when absent.
func (c *WorkflowCatalog) GetWorkflowInfo(workflowID string) (map[string]any, error) {
	merged, err := c.getMergedWorkflows(false)
	if err != nil {
		return nil, err
	}
	v, ok := merged.Get(workflowID)
	if !ok {
		return nil, nil
	}
	wf := v.(*orderedObject)
	if !wf.Has("id") {
		wf.Set("id", workflowID)
	}
	return orderedToMap(wf), nil
}

// GetCatalogConfigs returns the current catalog configuration as a list of maps.
func (c *WorkflowCatalog) GetCatalogConfigs() ([]map[string]any, error) {
	entries, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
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
	return out, nil
}

// AddCatalog adds a catalog source to the project-level config. An empty name
// selects the default catalog-N name.
func (c *WorkflowCatalog) AddCatalog(urlStr, name string) error {
	if err := validateWorkflowCatalogURL(urlStr); err != nil {
		return err
	}
	configPath := filepath.Join(c.ProjectRoot, ".specify", "workflow-catalogs.yml")

	root, err := readCatalogConfigRoot(configPath, func(msg string) error {
		return &WorkflowValidationError{Message: msg}
	})
	if err != nil {
		return err
	}

	catNode := mappingGet(root, "catalogs")
	if catNode == nil {
		catNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mappingSet(root, "catalogs", catNode)
	} else if catNode.Kind != yaml.SequenceNode {
		return &WorkflowValidationError{Message: "Catalog config 'catalogs' must be a list."}
	}

	for _, item := range catNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if uNode := mappingGet(item, "url"); uNode != nil && uNode.Value == urlStr {
			return &WorkflowValidationError{Message: "Catalog URL already configured: " + urlStr}
		}
	}

	maxPriority := maxCatalogPriority(catNode)
	entryName := name
	if entryName == "" {
		entryName = fmt.Sprintf("catalog-%d", len(catNode.Content)+1)
	}
	catNode.Content = append(catNode.Content, newCatalogEntryNode(entryName, urlStr, maxPriority+1))

	out, err := yaml.Marshal(root)
	if err != nil {
		return &WorkflowValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		return &WorkflowValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.WriteFile(configPath, out, 0o644); err != nil {
		return &WorkflowValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	return nil
}

// RemoveCatalog removes a catalog source by 0-based index and returns its name.
func (c *WorkflowCatalog) RemoveCatalog(index int) (string, error) {
	configPath := filepath.Join(c.ProjectRoot, ".specify", "workflow-catalogs.yml")
	if !pathExists(configPath) {
		return "", &WorkflowValidationError{Message: "No catalog config file found."}
	}
	root, err := readCatalogConfigRoot(configPath, func(msg string) error {
		return &WorkflowValidationError{Message: msg}
	})
	if err != nil {
		return "", err
	}

	catNode := mappingGet(root, "catalogs")
	var items []*yaml.Node
	if catNode != nil {
		if catNode.Kind != yaml.SequenceNode {
			return "", &WorkflowValidationError{Message: "Catalog config 'catalogs' must be a list."}
		}
		items = catNode.Content
	}

	if index < 0 || index >= len(items) {
		return "", &WorkflowValidationError{Message: fmt.Sprintf(
			"Catalog index %d out of range (0-%d).", index, len(items)-1)}
	}

	removed := items[index]
	newItems := append(items[:index:index], items[index+1:]...)
	if catNode == nil {
		catNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mappingSet(root, "catalogs", catNode)
	}
	catNode.Content = newItems

	out, err := yaml.Marshal(root)
	if err != nil {
		return "", &WorkflowValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.WriteFile(configPath, out, 0o644); err != nil {
		return "", &WorkflowValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}

	name := fmt.Sprintf("catalog-%d", index+1)
	if removed.Kind == yaml.MappingNode {
		if nNode := mappingGet(removed, "name"); nNode != nil {
			name = nNode.Value
		}
	}
	return name, nil
}

// ---------------------------------------------------------------------------
// YAML node helpers (order-preserving catalog config read/write)
// ---------------------------------------------------------------------------

func newMappingNode() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func scalarStr(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
func scalarInt(n int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(n)}
}
func scalarBool(b bool) *yaml.Node {
	v := "false"
	if b {
		v = "true"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: v}
}

func mappingGet(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func mappingSet(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content, scalarStr(key), val)
}

func newCatalogEntryNode(name, urlStr string, priority int) *yaml.Node {
	n := newMappingNode()
	mappingSet(n, "name", scalarStr(name))
	mappingSet(n, "url", scalarStr(urlStr))
	mappingSet(n, "priority", scalarInt(priority))
	mappingSet(n, "install_allowed", scalarBool(true))
	mappingSet(n, "description", scalarStr(""))
	return n
}

func maxCatalogPriority(catNode *yaml.Node) int {
	priorities := []int{}
	for _, item := range catNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		p := 0
		if pNode := mappingGet(item, "priority"); pNode != nil {
			if v, err := strconv.Atoi(strings.TrimSpace(pNode.Value)); err == nil {
				p = v
			}
		}
		priorities = append(priorities, p)
	}
	if len(priorities) == 0 {
		return 0
	}
	m := priorities[0]
	for _, p := range priorities[1:] {
		if p > m {
			m = p
		}
	}
	return m
}

// readCatalogConfigRoot reads a catalog config file into a root mapping node,
// returning a fresh empty mapping for a missing/empty/null document and a
// validation error (via mkErr) for an unreadable/malformed/non-mapping file.
func readCatalogConfigRoot(configPath string, mkErr func(string) error) (*yaml.Node, error) {
	if !pathExists(configPath) {
		return newMappingNode(), nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, mkErr(fmt.Sprintf("Catalog config file is unreadable or malformed: %s", err))
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, mkErr(fmt.Sprintf("Catalog config file is unreadable or malformed: %s", err))
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return newMappingNode(), nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.MappingNode {
		return root, nil
	}
	if root.Kind == yaml.ScalarNode && (root.Tag == "!!null" || root.Value == "") {
		return newMappingNode(), nil
	}
	return nil, mkErr("Catalog config file is corrupted (expected a mapping).")
}

// ---------------------------------------------------------------------------
// StepRegistry
// ---------------------------------------------------------------------------

const (
	stepRegistryFile          = "step-registry.json"
	stepRegistrySchemaVersion = "1.0"
)

// StepRegistry manages the registry of installed custom step types, tracked in
// .specify/workflows/steps/step-registry.json. Ported from Python StepRegistry,
// including its symlink defense-in-depth. Note this StepRegistry (installed
// custom step types on disk) is distinct from the in-process step-type registry
// in registry.go.
type StepRegistry struct {
	ProjectRoot  string
	StepsDir     string
	RegistryPath string
	Data         *orderedObject
}

// NewStepRegistry constructs a step registry rooted at projectRoot and loads the
// existing registry file (or a default when missing/corrupted/symlinked).
func NewStepRegistry(projectRoot string) *StepRegistry {
	stepsDir := filepath.Join(projectRoot, ".specify", "workflows", "steps")
	r := &StepRegistry{
		ProjectRoot:  projectRoot,
		StepsDir:     stepsDir,
		RegistryPath: filepath.Join(stepsDir, stepRegistryFile),
	}
	r.Data = r.load()
	return r
}

func newDefaultStepRegistry() *orderedObject {
	d := newOrderedObject()
	d.Set("schema_version", stepRegistrySchemaVersion)
	d.Set("steps", newOrderedObject())
	return d
}

// hasSymlinkedParent reports whether any directory under
// .specify/workflows/steps is a symlink.
func (r *StepRegistry) hasSymlinkedParent() bool {
	current := r.ProjectRoot
	for _, part := range []string{".specify", "workflows", "steps"} {
		current = filepath.Join(current, part)
		if isSymlink(current) {
			return true
		}
	}
	return false
}

func (r *StepRegistry) load() *orderedObject {
	def := newDefaultStepRegistry()
	if r.hasSymlinkedParent() {
		return def
	}
	if isSymlink(r.RegistryPath) {
		return def
	}
	if pathExists(r.RegistryPath) {
		data, err := os.ReadFile(r.RegistryPath)
		if err != nil {
			return def
		}
		v, err := decodeOrdered(data)
		if err != nil {
			return def
		}
		obj, ok := v.(*orderedObject)
		if !ok {
			return def
		}
		if sv, ok := obj.Get("steps"); !ok {
			obj.Set("steps", newOrderedObject())
		} else if _, ok := sv.(*orderedObject); !ok {
			obj.Set("steps", newOrderedObject())
		}
		return obj
	}
	return def
}

func (r *StepRegistry) steps() *orderedObject {
	if v, ok := r.Data.Get("steps"); ok {
		if o, ok := v.(*orderedObject); ok {
			return o
		}
	}
	o := newOrderedObject()
	r.Data.Set("steps", o)
	return o
}

// Save persists the registry, refusing symlinked paths and wrapping filesystem
// errors as *StepValidationError.
func (r *StepRegistry) Save() error {
	if r.hasSymlinkedParent() || isSymlink(r.RegistryPath) {
		return &StepValidationError{Message: "Refusing to write step registry through a symlinked path."}
	}
	if err := os.MkdirAll(r.StepsDir, 0o755); err != nil {
		return &StepValidationError{Message: fmt.Sprintf("Failed to write step registry at %s: %s", r.RegistryPath, err)}
	}
	if err := os.WriteFile(r.RegistryPath, pyDump(r.Data, 2), 0o644); err != nil {
		return &StepValidationError{Message: fmt.Sprintf("Failed to write step registry at %s: %s", r.RegistryPath, err)}
	}
	return nil
}

// Add adds or updates an installed step entry (deep-copying metadata) and saves.
// metadata is supplied as ordered []Field so the written JSON matches Python's
// insertion-ordered dict byte-for-byte.
func (r *StepRegistry) Add(stepID string, metadata []Field) error {
	st := r.steps()
	var existingInstalledAt any
	if ev, ok := st.Get(stepID); ok {
		if eo, ok := ev.(*orderedObject); ok {
			if iv, ok := eo.Get("installed_at"); ok {
				existingInstalledAt = iv
			}
		}
	}
	meta := fieldsToOrdered(metadata)
	if existingInstalledAt != nil {
		meta.Set("installed_at", existingInstalledAt)
	} else {
		meta.Set("installed_at", isoformatUTC(time.Now()))
	}
	meta.Set("updated_at", isoformatUTC(time.Now()))
	st.Set(stepID, meta)
	return r.Save()
}

// Remove removes an installed step entry, returning true when it existed.
func (r *StepRegistry) Remove(stepID string) (bool, error) {
	st := r.steps()
	if st.Has(stepID) {
		st.Delete(stepID)
		return true, r.Save()
	}
	return false, nil
}

// Get returns the metadata for an installed step, or nil when absent.
func (r *StepRegistry) Get(stepID string) map[string]any {
	st := r.steps()
	if v, ok := st.Get(stepID); ok {
		if o, ok := v.(*orderedObject); ok {
			return orderedToMap(o)
		}
	}
	return nil
}

// List returns all installed steps keyed by ID.
func (r *StepRegistry) List() map[string]map[string]any {
	st := r.steps()
	out := make(map[string]map[string]any, len(st.keys))
	for _, k := range st.Keys() {
		v, _ := st.Get(k)
		if o, ok := v.(*orderedObject); ok {
			out[k] = orderedToMap(o)
		} else {
			out[k] = map[string]any{}
		}
	}
	return out
}

// IsInstalled reports whether a step is installed.
func (r *StepRegistry) IsInstalled(stepID string) bool {
	return r.steps().Has(stepID)
}

// ---------------------------------------------------------------------------
// StepCatalogEntry
// ---------------------------------------------------------------------------

// StepCatalogEntry represents a single step catalog source in the catalog stack.
type StepCatalogEntry struct {
	URL            string
	Name           string
	Priority       int
	InstallAllowed bool
	Description    string
}

// ---------------------------------------------------------------------------
// StepCatalog
// ---------------------------------------------------------------------------

const (
	stepDefaultCatalogURL   = "https://raw.githubusercontent.com/github/spec-kit/main/workflows/step-catalog.json"
	stepCommunityCatalogURL = "https://raw.githubusercontent.com/github/spec-kit/main/workflows/step-catalog.community.json"
)

// StepCatalog manages step catalog fetching, caching, and searching. Ported
// from Python StepCatalog.
type StepCatalog struct {
	ProjectRoot string
	StepsDir    string
	CacheDir    string
}

// NewStepCatalog constructs a step catalog rooted at projectRoot.
func NewStepCatalog(projectRoot string) *StepCatalog {
	stepsDir := filepath.Join(projectRoot, ".specify", "workflows", "steps")
	return &StepCatalog{
		ProjectRoot: projectRoot,
		StepsDir:    stepsDir,
		CacheDir:    filepath.Join(stepsDir, ".cache"),
	}
}

// isCachePathSafe returns false if any component of the cache path is a symlink.
func (c *StepCatalog) isCachePathSafe() bool {
	current := c.ProjectRoot
	for _, part := range []string{".specify", "workflows", "steps", ".cache"} {
		current = filepath.Join(current, part)
		if isSymlink(current) {
			return false
		}
	}
	return true
}

func validateStepCatalogURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocal) {
		return &StepValidationError{Message: fmt.Sprintf(
			"Catalog URL must use HTTPS (got %s://). HTTP is only allowed for localhost.", scheme)}
	}
	if host == "" {
		return &StepValidationError{Message: "Catalog URL must be a valid URL with a host."}
	}
	return nil
}

func (c *StepCatalog) loadCatalogConfig(configPath string) ([]StepCatalogEntry, error) {
	if !pathExists(configPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, &StepValidationError{Message: fmt.Sprintf("Failed to read catalog config %s: %s", configPath, err)}
	}
	var data any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		return nil, &StepValidationError{Message: fmt.Sprintf("Failed to read catalog config %s: %s", configPath, err)}
	}
	if data == nil {
		data = map[string]any{}
	}
	dm, ok := asStringMap(data)
	if !ok {
		return nil, &StepValidationError{Message: fmt.Sprintf(
			"Invalid catalog config: expected a mapping, got %s", pyTypeName(data))}
	}
	catalogsData := dm["catalogs"]
	if isFalsy(catalogsData) {
		return nil, nil
	}
	cl, ok := catalogsData.([]any)
	if !ok {
		return nil, &StepValidationError{Message: fmt.Sprintf(
			"Invalid catalog config: 'catalogs' must be a list, got %s", pyTypeName(catalogsData))}
	}
	var entries []StepCatalogEntry
	for idx, item := range cl {
		im, ok := asStringMap(item)
		if !ok {
			return nil, &StepValidationError{Message: fmt.Sprintf(
				"Invalid catalog entry at index %d: expected a mapping, got %s", idx, pyTypeName(item))}
		}
		urlStr := strings.TrimSpace(asPyStr(im["url"], ""))
		if urlStr == "" {
			continue
		}
		if err := validateStepCatalogURL(urlStr); err != nil {
			return nil, err
		}
		priority := idx + 1
		if pv, has := im["priority"]; has {
			n, ok := pyInt(pv)
			if !ok {
				return nil, &StepValidationError{Message: fmt.Sprintf(
					"Invalid priority for catalog '%s': expected integer, got %s",
					catalogNameForError(im, idx), pyRepr(pv))}
			}
			priority = n
		}
		entries = append(entries, StepCatalogEntry{
			URL:            urlStr,
			Name:           asPyStr(im["name"], fmt.Sprintf("catalog-%d", idx+1)),
			Priority:       priority,
			InstallAllowed: coerceInstallAllowed(im["install_allowed"]),
			Description:    asPyStr(im["description"], ""),
		})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
	if len(entries) == 0 {
		return nil, &StepValidationError{Message: fmt.Sprintf(
			"Catalog config %s contains %d entries but none have valid URLs.", configPath, len(cl))}
	}
	return entries, nil
}

// GetActiveCatalogs returns the ordered list of active step catalogs.
func (c *StepCatalog) GetActiveCatalogs() ([]StepCatalogEntry, error) {
	envURL := strings.TrimSpace(os.Getenv("SPECKIT_STEP_CATALOG_URL"))
	if envURL != "" {
		if err := validateStepCatalogURL(envURL); err != nil {
			return nil, err
		}
		return []StepCatalogEntry{{
			URL: envURL, Name: "env-override", Priority: 1, InstallAllowed: true,
			Description: "From SPECKIT_STEP_CATALOG_URL",
		}}, nil
	}

	projectConfig := filepath.Join(c.ProjectRoot, ".specify", "step-catalogs.yml")
	pe, err := c.loadCatalogConfig(projectConfig)
	if err != nil {
		return nil, err
	}
	if pe != nil {
		return pe, nil
	}

	if home, herr := os.UserHomeDir(); herr == nil {
		userConfig := filepath.Join(home, ".specify", "step-catalogs.yml")
		ue, err := c.loadCatalogConfig(userConfig)
		if err != nil {
			return nil, err
		}
		if ue != nil {
			return ue, nil
		}
	}

	return []StepCatalogEntry{
		{URL: stepDefaultCatalogURL, Name: "default", Priority: 1, InstallAllowed: true,
			Description: "Official step types"},
		{URL: stepCommunityCatalogURL, Name: "community", Priority: 2, InstallAllowed: false,
			Description: "Community-contributed step types (discovery only)"},
	}, nil
}

func (c *StepCatalog) getCachePaths(u string) (cacheFile, metaFile string) {
	sum := sha256.Sum256([]byte(u))
	h := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(c.CacheDir, "step-catalog-"+h+".json"),
		filepath.Join(c.CacheDir, "step-catalog-"+h+"-meta.json")
}

func (c *StepCatalog) isURLCacheValid(u string) bool {
	_, metaFile := c.getCachePaths(u)
	if !pathExists(metaFile) {
		return false
	}
	b, err := os.ReadFile(metaFile)
	if err != nil {
		return false
	}
	var meta map[string]any
	if err := json.Unmarshal(b, &meta); err != nil {
		return false
	}
	fetchedAt, _ := toFloat(meta["fetched_at"])
	now := float64(time.Now().UnixNano()) / 1e9
	return (now - fetchedAt) < catalogCacheDuration
}

func (c *StepCatalog) fetchSingleCatalog(entry StepCatalogEntry, forceRefresh bool) (*orderedObject, error) {
	cacheSafe := c.isCachePathSafe()
	cacheFile, metaFile := c.getCachePaths(entry.URL)

	if cacheSafe && !forceRefresh && c.isURLCacheValid(entry.URL) {
		if b, err := os.ReadFile(cacheFile); err == nil {
			if v, err := decodeOrdered(b); err == nil {
				if o, ok := v.(*orderedObject); ok {
					return o, nil
				}
			}
		}
	}

	if err := validateStepFetchURL(entry.URL); err != nil {
		return nil, err
	}

	var data *orderedObject
	var fetchErr error
	if OpenURL == nil {
		fetchErr = errors.New("HTTP support is not available")
	} else {
		resp, err := OpenURL(entry.URL, 30)
		if err != nil {
			fetchErr = err
		} else {
			func() {
				defer resp.Close()
				if err := validateStepFetchURL(resp.GetURL()); err != nil {
					fetchErr = err
					return
				}
				b, err := io.ReadAll(resp)
				if err != nil {
					fetchErr = err
					return
				}
				v, err := decodeOrdered(b)
				if err != nil {
					fetchErr = err
					return
				}
				if o, ok := v.(*orderedObject); ok {
					data = o
				}
			}()
		}
	}

	if fetchErr != nil {
		if cacheSafe {
			if b, err := os.ReadFile(cacheFile); err == nil {
				if v, err := decodeOrdered(b); err == nil {
					if o, ok := v.(*orderedObject); ok {
						return o, nil
					}
				}
			}
		}
		return nil, &StepCatalogError{Message: fmt.Sprintf(
			"Failed to fetch catalog from %s: %v", entry.URL, fetchErr)}
	}

	if data == nil {
		return nil, &StepCatalogError{Message: fmt.Sprintf(
			"Catalog from %s is not a valid JSON object.", entry.URL)}
	}

	if cacheSafe {
		if err := os.MkdirAll(c.CacheDir, 0o755); err == nil {
			_ = os.WriteFile(cacheFile, pyDump(data, 2), 0o644)
			_ = os.WriteFile(metaFile, metaCacheBytes(entry.URL), 0o644)
		}
	}

	return data, nil
}

func validateStepFetchURL(rawurl string) error {
	scheme, host := parseSchemeHost(rawurl)
	isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if scheme != "https" && !(scheme == "http" && isLocal) {
		return &StepCatalogError{Message: "Refusing to fetch catalog from non-HTTPS URL: " + rawurl}
	}
	if host == "" {
		return &StepCatalogError{Message: "Refusing to fetch catalog from URL with no hostname: " + rawurl}
	}
	return nil
}

func (c *StepCatalog) getMergedSteps(forceRefresh bool) (*orderedObject, error) {
	catalogs, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
	merged := newOrderedObject()
	fetchErrors := 0

	for i := len(catalogs) - 1; i >= 0; i-- {
		entry := catalogs[i]
		data, err := c.fetchSingleCatalog(entry, forceRefresh)
		if err != nil {
			if isStepCatalogError(err) {
				fetchErrors++
				continue
			}
			return nil, err
		}
		stepsVal, _ := data.Get("steps")
		switch s := stepsVal.(type) {
		case *orderedObject:
			for _, id := range s.Keys() {
				v, _ := s.Get(id)
				so, ok := v.(*orderedObject)
				if !ok {
					continue
				}
				so.Set("_catalog_name", entry.Name)
				so.Set("_install_allowed", entry.InstallAllowed)
				merged.Set(id, so)
			}
		case []any:
			for _, v := range s {
				so, ok := v.(*orderedObject)
				if !ok {
					continue
				}
				rawID, hasID := so.Get("id")
				if !hasID || rawID == nil {
					continue
				}
				id := strings.TrimSpace(pyStr(rawID))
				if id != "" {
					so.Set("id", id)
					so.Set("_catalog_name", entry.Name)
					so.Set("_install_allowed", entry.InstallAllowed)
					merged.Set(id, so)
				}
			}
		}
	}
	if fetchErrors == len(catalogs) && len(catalogs) > 0 {
		return nil, &StepCatalogError{Message: "All configured step catalogs failed to fetch."}
	}
	return merged, nil
}

// Search searches step types across all configured catalogs. An empty query
// disables the query filter (Python None).
func (c *StepCatalog) Search(query string) ([]map[string]any, error) {
	merged, err := c.getMergedSteps(false)
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	for _, id := range merged.Keys() {
		v, _ := merged.Get(id)
		step := v.(*orderedObject)
		if !step.Has("id") {
			step.Set("id", id)
		}
		if query != "" {
			q := strings.ToLower(query)
			searchable := strings.ToLower(strings.Join([]string{
				stepStr(getOrNil(step, "name")),
				stepStr(getOrNil(step, "description")),
				stepStr(getOrNil(step, "id")),
			}, " "))
			if !strings.Contains(searchable, q) {
				continue
			}
		}
		results = append(results, orderedToMap(step))
	}
	return results, nil
}

// stepStr mirrors str(step_data.get(key) or "") in the step search: nil and
// falsy values become "".
func stepStr(v any) string {
	if v == nil || isFalsy(v) {
		return ""
	}
	return pyStr(v)
}

// GetStepInfo returns details for a specific step, or nil when absent.
func (c *StepCatalog) GetStepInfo(stepID string) (map[string]any, error) {
	merged, err := c.getMergedSteps(false)
	if err != nil {
		return nil, err
	}
	v, ok := merged.Get(stepID)
	if !ok {
		return nil, nil
	}
	step := v.(*orderedObject)
	if !step.Has("id") {
		step.Set("id", stepID)
	}
	return orderedToMap(step), nil
}

// GetCatalogConfigs returns the current catalog configuration as a list of maps.
func (c *StepCatalog) GetCatalogConfigs() ([]map[string]any, error) {
	entries, err := c.GetActiveCatalogs()
	if err != nil {
		return nil, err
	}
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
	return out, nil
}

// AddCatalog adds a catalog source to the project-level config. An empty name
// selects the default catalog-N name.
func (c *StepCatalog) AddCatalog(urlStr, name string) error {
	if err := validateStepCatalogURL(urlStr); err != nil {
		return err
	}
	configPath := filepath.Join(c.ProjectRoot, ".specify", "step-catalogs.yml")

	root, err := readCatalogConfigRoot(configPath, func(msg string) error {
		return &StepValidationError{Message: msg}
	})
	if err != nil {
		return err
	}

	catNode := mappingGet(root, "catalogs")
	if catNode == nil {
		catNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mappingSet(root, "catalogs", catNode)
	} else if catNode.Kind != yaml.SequenceNode {
		return &StepValidationError{Message: "Catalog config 'catalogs' must be a list."}
	}

	for _, item := range catNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if uNode := mappingGet(item, "url"); uNode != nil && uNode.Value == urlStr {
			return &StepValidationError{Message: "Catalog URL already configured: " + urlStr}
		}
	}

	maxPriority := maxCatalogPriority(catNode)
	entryName := name
	if entryName == "" {
		entryName = fmt.Sprintf("catalog-%d", len(catNode.Content)+1)
	}
	catNode.Content = append(catNode.Content, newCatalogEntryNode(entryName, urlStr, maxPriority+1))

	out, err := yaml.Marshal(root)
	if err != nil {
		return &StepValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		return &StepValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.WriteFile(configPath, out, 0o644); err != nil {
		return &StepValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	return nil
}

// RemoveCatalog removes a step catalog source by 0-based index and returns its name.
func (c *StepCatalog) RemoveCatalog(index int) (string, error) {
	configPath := filepath.Join(c.ProjectRoot, ".specify", "step-catalogs.yml")
	if !pathExists(configPath) {
		return "", &StepValidationError{Message: "No step catalog config file found."}
	}
	root, err := readCatalogConfigRoot(configPath, func(msg string) error {
		return &StepValidationError{Message: msg}
	})
	if err != nil {
		return "", err
	}

	catNode := mappingGet(root, "catalogs")
	var items []*yaml.Node
	if catNode != nil {
		if catNode.Kind != yaml.SequenceNode {
			return "", &StepValidationError{Message: "Catalog config 'catalogs' must be a list."}
		}
		items = catNode.Content
	}

	if index < 0 || index >= len(items) {
		return "", &StepValidationError{Message: fmt.Sprintf(
			"Catalog index %d out of range (0-%d).", index, len(items)-1)}
	}

	removed := items[index]
	newItems := append(items[:index:index], items[index+1:]...)
	if catNode == nil {
		catNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mappingSet(root, "catalogs", catNode)
	}
	catNode.Content = newItems

	out, err := yaml.Marshal(root)
	if err != nil {
		return "", &StepValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.WriteFile(configPath, out, 0o644); err != nil {
		return "", &StepValidationError{Message: fmt.Sprintf("Failed to write catalog config %s: %s", configPath, err)}
	}

	name := fmt.Sprintf("catalog-%d", index+1)
	if removed.Kind == yaml.MappingNode {
		if nNode := mappingGet(removed, "name"); nNode != nil {
			name = nNode.Value
		}
	}
	return name, nil
}
