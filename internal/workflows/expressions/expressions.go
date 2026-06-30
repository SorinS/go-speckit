// Package expressions ports src/specify_cli/workflows/expressions.py.
//
// It provides a sandboxed expression evaluator for workflow templates: a safe
// Jinja2 subset for evaluating expressions in workflow YAML. Templates cannot
// perform file I/O, import modules, or run arbitrary code — the evaluator only
// walks the namespace and applies a fixed set of filters.
//
// The Python source raises exceptions for the strict-filter error paths; this
// Go port translates those into returned errors. The user-visible ValueError
// strings are reproduced byte-for-byte, except the "invalid JSON" suffix, which
// originates in Python's json.JSONDecodeError and cannot be reproduced from Go's
// encoding/json (see the noted deviation on filterFromJSON).
package expressions

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// registeredFilters lists the filters the expression evaluator recognizes. Used
// to tell a *registered* filter used in an unsupported form (e.g. `| join` with
// no argument) apart from a genuinely unknown filter name, so each raises an
// error that names the real problem. Ports _REGISTERED_FILTERS.
var registeredFilters = []string{
	"default",
	"join",
	"map",
	"contains",
	"from_json",
}

// -- Custom filters -------------------------------------------------------

// filterDefault returns defaultValue when value is nil or empty string.
// Ports _filter_default.
func filterDefault(value any, defaultValue any) any {
	if value == nil {
		return defaultValue
	}
	if s, ok := value.(string); ok && s == "" {
		return defaultValue
	}
	return value
}

// filterJoin joins a list into a string with separator. Ports _filter_join.
func filterJoin(value any, separator string) string {
	if list, ok := value.([]any); ok {
		parts := make([]string, len(list))
		for i, v := range list {
			parts[i] = pyStr(v)
		}
		return strings.Join(parts, separator)
	}
	return pyStr(value)
}

// filterMap maps a list of dicts to a specific attribute. Ports _filter_map.
func filterMap(value any, attr string) []any {
	list, ok := value.([]any)
	if !ok {
		return []any{}
	}
	// Support dot notation: "result.status" → item["result"]["status"].
	parts := strings.Split(attr, ".")
	result := make([]any, 0, len(list))
	for _, item := range list {
		if _, ok := asStringMap(item); ok {
			var v any = item
			for _, part := range parts {
				if m, ok := asStringMap(v); ok {
					v = m[part]
				} else {
					v = nil
					break
				}
			}
			result = append(result, v)
		} else {
			result = append(result, item)
		}
	}
	return result
}

// filterContains checks if a string or list contains substring.
// Ports _filter_contains.
func filterContains(value any, substring any) bool {
	switch v := value.(type) {
	case string:
		sub, ok := substring.(string)
		if !ok {
			// Python `substring in <str>` raises TypeError for a non-str
			// substring; return false to avoid a panic (deviation).
			return false
		}
		return strings.Contains(v, sub)
	case []any:
		for _, e := range v {
			if pyEqual(e, substring) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// filterFromJSON parses a JSON string into a typed value (list/dict/scalar).
//
// Returns an error on non-string input or invalid JSON — a parse failure here
// means the pipeline wiring is wrong, and silently passing the unparsed value
// through would hide it. Ports _filter_from_json.
//
// Deviation: the "invalid JSON" suffix comes from Go's encoding/json error and
// does not match Python's json.JSONDecodeError text. The prefix is identical.
func filterFromJSON(value any) (any, error) {
	s, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("from_json: expected a JSON string, got %s", pyTypeName(value))
	}
	parsed, err := jsonLoads(s)
	if err != nil {
		return nil, fmt.Errorf("from_json: invalid JSON: %s", err)
	}
	return parsed, nil
}

// jsonLoads mimics Python's json.loads: it parses exactly one JSON value and
// rejects trailing data, and decodes JSON numbers as int64 when integral or
// float64 otherwise (matching Python's int/float distinction).
func jsonLoads(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	// Reject trailing data (Python raises "Extra data"). dec.More() is only
	// reliable inside arrays/objects, so probe for a second value instead.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("Extra data")
		}
		return nil, err
	}
	return convertJSONNumbers(raw), nil
}

// convertJSONNumbers walks a decoded structure and converts json.Number values
// to int64 (integral) or float64, matching Python's json int/float typing.
func convertJSONNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := string(x)
		if strings.ContainsAny(s, ".eE") {
			f, _ := x.Float64()
			return f
		}
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case []any:
		for i := range x {
			x[i] = convertJSONNumbers(x[i])
		}
		return x
	case map[string]any:
		for k := range x {
			x[k] = convertJSONNumbers(x[k])
		}
		return x
	default:
		return v
	}
}

// -- Expression resolution ------------------------------------------------

var (
	exprPattern     = regexp.MustCompile(`\{\{(.+?)\}\}`)
	exprFullPattern = regexp.MustCompile(`^\{\{(.+?)\}\}$`)
	idxRe           = regexp.MustCompile(`^([\w-]+)\[(\d+)\]$`)
	wordRe          = regexp.MustCompile(`^\w+`)
	filterCallRe    = regexp.MustCompile(`^(\w+)\((.+)\)`)
)

// resolveDotPath resolves a dotted path like "steps.specify.output.file"
// against obj. Supports dict key access and list indexing (e.g. "task_list[0]").
// Ports _resolve_dot_path.
func resolveDotPath(obj any, path string) any {
	parts := strings.Split(path, ".")
	current := obj
	for _, part := range parts {
		if m := idxRe.FindStringSubmatch(part); m != nil {
			// Handle list indexing: name[0].
			key := m[1]
			idx, _ := strconv.Atoi(m[2])
			if d, ok := asStringMap(current); ok {
				current = d[key]
			} else {
				return nil
			}
			if list, ok := current.([]any); ok && idx >= 0 && idx < len(list) {
				current = list[idx]
			} else {
				return nil
			}
		} else if d, ok := asStringMap(current); ok {
			current = d[part]
		} else {
			return nil
		}
		if current == nil {
			return nil
		}
	}
	return current
}

// buildNamespace builds the variable namespace from a StepContext.
// Ports _build_namespace.
func buildNamespace(context any) map[string]any {
	ns := map[string]any{}
	if v, ok := contextField(context, "inputs"); ok {
		ns["inputs"] = orEmptyMap(v)
	}
	if v, ok := contextField(context, "steps"); ok {
		ns["steps"] = orEmptyMap(v)
	}
	if v, ok := contextField(context, "item"); ok {
		ns["item"] = v
	}
	if v, ok := contextField(context, "fan_in"); ok {
		ns["fan_in"] = orEmptyMap(v)
	}
	// Engine-managed runtime metadata. Always present (even outside a run) so
	// templates referencing it never error: run_id falls back to an empty string
	// when no run is active. Mirrors `getattr(context, "run_id", None) or ""`.
	var runID any = ""
	if v, ok := contextField(context, "run_id"); ok && truthy(v) {
		runID = v
	}
	ns["context"] = map[string]any{"run_id": runID}
	return ns
}

// orEmptyMap mirrors Python's `value or {}`: a falsy value becomes an empty map.
func orEmptyMap(v any) any {
	if truthy(v) {
		return v
	}
	return map[string]any{}
}

// contextField mirrors Python's hasattr/getattr against a duck-typed context.
// It accepts a map[string]any keyed by the snake_case name, or a struct (or
// pointer to one) whose exported field name matches after lowercasing and
// stripping underscores (so "fan_in" matches FanIn and "run_id" matches RunID).
func contextField(context any, name string) (any, bool) {
	if context == nil {
		return nil, false
	}
	if m, ok := context.(map[string]any); ok {
		v, present := m[name]
		return v, present
	}
	rv := reflect.ValueOf(context)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, false
	}
	target := strings.ReplaceAll(name, "_", "")
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if sf.PkgPath != "" { // unexported
			continue
		}
		norm := strings.ToLower(strings.ReplaceAll(sf.Name, "_", ""))
		if norm == target {
			return rv.Field(i).Interface(), true
		}
	}
	return nil, false
}

// splitTopLevelCommas splits text on commas that are not inside quotes or nested
// brackets. Ports _split_top_level_commas.
func splitTopLevelCommas(text string) []string {
	var parts []string
	var buf strings.Builder
	var quote rune
	depth := 0
	for _, ch := range text {
		switch {
		case quote != 0:
			buf.WriteRune(ch)
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
			buf.WriteRune(ch)
		case ch == '(' || ch == '[' || ch == '{':
			depth++
			buf.WriteRune(ch)
		case ch == ')' || ch == ']' || ch == '}':
			if depth > 0 {
				depth--
			}
			buf.WriteRune(ch)
		case ch == ',' && depth == 0:
			parts = append(parts, buf.String())
			buf.Reset()
		default:
			buf.WriteRune(ch)
		}
	}
	parts = append(parts, buf.String())
	return parts
}

// findTopLevel returns the byte index of the first occurrence of token in text
// that lies outside any quoted string or nested bracket, or -1 if there is none.
// Ports _find_top_level. (Python uses codepoint indices; Go uses byte indices.
// Both are internally consistent, so the substrings produced by slicing are
// identical.)
func findTopLevel(text, token string) int {
	var quote rune
	depth := 0
	for i, ch := range text {
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '(' || ch == '[' || ch == '{':
			depth++
		case ch == ')' || ch == ']' || ch == '}':
			if depth > 0 {
				depth--
			}
		case depth == 0 && strings.HasPrefix(text[i:], token):
			return i
		}
	}
	return -1
}

// leadingWord returns the leading \w+ run of s, or "" if s does not start with a
// word character. Mirrors Python's re.match(r"\w+", s).
func leadingWord(s string) string {
	return wordRe.FindString(s)
}

const filterExpectedMsg = "expected one of default or default('x'), join('sep'), " +
	"map('attr'), contains('s'), or from_json"

// evalSimple evaluates a simple expression against the namespace.
// Ports _evaluate_simple_expression.
//
// Supports:
//   - Dot-path access: steps.specify.output.file
//   - Comparisons: ==, !=, >, <, >=, <=
//   - Boolean operators: and, or, not
//   - in, not in
//   - Pipe filters: | default('...'), | join(', '), | contains('...'),
//     | from_json, | map('...')
//   - String and numeric literals
func evalSimple(expr string, namespace map[string]any) (any, error) {
	expr = strings.TrimSpace(expr)

	// String literal — only when the WHOLE expression is one quoted string, i.e.
	// the opening quote's matching close is the final character. A genuine single
	// literal short-circuits here so quoted strings containing `|` or operator
	// keywords are not mis-parsed downstream.
	if len(expr) > 0 && (expr[0] == '\'' || expr[0] == '"') {
		rel := strings.IndexByte(expr[1:], expr[0])
		if rel != -1 && rel+1 == len(expr)-1 {
			return expr[1 : len(expr)-1], nil
		}
	}

	// Handle pipe filters. Detect the pipe at the top level only, so a literal
	// '|' inside a quoted operand or nested brackets is not mistaken for a filter
	// separator.
	if pipeIdx := findTopLevel(expr, "|"); pipeIdx != -1 {
		value, err := evalSimple(strings.TrimSpace(expr[:pipeIdx]), namespace)
		if err != nil {
			return nil, err
		}
		filterExpr := strings.TrimSpace(expr[pipeIdx+1:])

		// `from_json` is strict: it takes no arguments and tolerates no trailing
		// tokens. Match on the leading filter name and require the whole filter to
		// be exactly `from_json`, so every mis-wired form fails loudly.
		if leadingWord(filterExpr) == "from_json" {
			if filterExpr != "from_json" {
				return nil, fmt.Errorf(
					"from_json: expected '| from_json' with no arguments or "+
						"trailing tokens, got '| %s'", filterExpr)
			}
			return filterFromJSON(value)
		}

		// Parse filter name and argument.
		if m := filterCallRe.FindStringSubmatch(filterExpr); m != nil {
			fname := m[1]
			farg, err := evalSimple(strings.TrimSpace(m[2]), namespace)
			if err != nil {
				return nil, err
			}
			switch fname {
			case "default":
				return filterDefault(value, farg), nil
			case "join":
				return filterJoin(value, toStr(farg)), nil
			case "map":
				return filterMap(value, toStr(farg)), nil
			case "contains":
				return filterContains(value, farg), nil
			}
		}
		// Filter without args.
		if filterExpr == "default" {
			return filterDefault(value, ""), nil
		}
		// No recognized filter matched. Fail loudly rather than silently returning
		// the unfiltered value. Distinguish a *registered* filter used in an
		// unsupported form from a genuinely unknown filter name, so the message
		// names the real problem instead of calling a known filter "unknown".
		name := leadingWord(filterExpr)
		if name == "" {
			name = filterExpr
		}
		if containsStr(registeredFilters, name) {
			return nil, fmt.Errorf(
				"filter '%s' used in an unsupported form (got '| %s'): %s",
				name, filterExpr, filterExpectedMsg)
		}
		return nil, fmt.Errorf(
			"unknown filter '%s': %s (got '| %s')",
			name, filterExpectedMsg, filterExpr)
	}

	// Boolean operators — parse 'or' first (lower precedence) so that
	// 'a or b and c' is evaluated as 'a or (b and c)'. Both operands are
	// evaluated (no short-circuit), mirroring the Python implementation.
	if orIdx := findTopLevel(expr, " or "); orIdx != -1 {
		left, err := evalSimple(strings.TrimSpace(expr[:orIdx]), namespace)
		if err != nil {
			return nil, err
		}
		right, err := evalSimple(strings.TrimSpace(expr[orIdx+4:]), namespace)
		if err != nil {
			return nil, err
		}
		return truthy(left) || truthy(right), nil
	}

	if andIdx := findTopLevel(expr, " and "); andIdx != -1 {
		left, err := evalSimple(strings.TrimSpace(expr[:andIdx]), namespace)
		if err != nil {
			return nil, err
		}
		right, err := evalSimple(strings.TrimSpace(expr[andIdx+5:]), namespace)
		if err != nil {
			return nil, err
		}
		return truthy(left) && truthy(right), nil
	}

	if strings.HasPrefix(expr, "not ") {
		inner, err := evalSimple(strings.TrimSpace(expr[4:]), namespace)
		if err != nil {
			return nil, err
		}
		return !truthy(inner), nil
	}

	// Comparison operators (order matters — check multi-char ops first). Split at
	// the first top-level occurrence so an operator inside a quoted operand is
	// ignored.
	for _, op := range []string{"!=", "==", ">=", "<=", ">", "<", " not in ", " in "} {
		opIdx := findTopLevel(expr, op)
		if opIdx == -1 {
			continue
		}
		left, err := evalSimple(strings.TrimSpace(expr[:opIdx]), namespace)
		if err != nil {
			return nil, err
		}
		right, err := evalSimple(strings.TrimSpace(expr[opIdx+len(op):]), namespace)
		if err != nil {
			return nil, err
		}
		switch op {
		case "==":
			return pyEqual(left, right), nil
		case "!=":
			return !pyEqual(left, right), nil
		case ">":
			return safeCompare(left, right, ">"), nil
		case "<":
			return safeCompare(left, right, "<"), nil
		case ">=":
			return safeCompare(left, right, ">="), nil
		case "<=":
			return safeCompare(left, right, "<="), nil
		case " in ":
			if right == nil {
				return false, nil
			}
			return pyIn(left, right), nil
		case " not in ":
			if right == nil {
				return true, nil
			}
			return !pyIn(left, right), nil
		}
	}

	// Numeric literal. Guard against hex floats (e.g. "0x1.8p3"), which Go's
	// ParseFloat accepts but Python's float() rejects.
	if strings.Contains(expr, ".") {
		if !strings.ContainsAny(expr, "xX") {
			if f, err := strconv.ParseFloat(expr, 64); err == nil {
				return f, nil
			}
		}
	} else {
		if i, err := strconv.ParseInt(expr, 10, 64); err == nil {
			return i, nil
		}
	}

	// Boolean literal.
	switch strings.ToLower(expr) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "none", "null":
		return nil, nil
	}

	// List literal (simple).
	if strings.HasPrefix(expr, "[") && strings.HasSuffix(expr, "]") {
		inner := strings.TrimSpace(expr[1 : len(expr)-1])
		if inner == "" {
			return []any{}, nil
		}
		items := []any{}
		for _, part := range splitTopLevelCommas(inner) {
			v, err := evalSimple(strings.TrimSpace(part), namespace)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		return items, nil
	}

	// Variable reference (dot-path).
	return resolveDotPath(namespace, expr), nil
}

// safeCompare safely compares two values, coercing types when possible.
// Ports _safe_compare. Only numbers (and numeric strings, and booleans treated
// as 1/0) compare; anything else yields false.
func safeCompare(left, right any, op string) bool {
	l, ok := toComparableNum(left)
	if !ok {
		return false
	}
	r, ok := toComparableNum(right)
	if !ok {
		return false
	}
	switch op {
	case ">":
		return l > r
	case "<":
		return l < r
	case ">=":
		return l >= r
	case "<=":
		return l <= r
	}
	return false
}

// toComparableNum coerces a value to float64 for comparison. Strings are parsed
// as float when they contain "." else as int (mirroring Python's
// `float(x) if "." in x else int(x)`); a parse failure yields ok=false.
func toComparableNum(v any) (float64, bool) {
	if s, ok := v.(string); ok {
		if strings.Contains(s, ".") {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return 0, false
			}
			return f, true
		}
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return float64(i), true
	}
	return asFloat(v)
}

// EvaluateExpression evaluates a template string with {{ ... }} expressions.
//
// If the entire string is a single expression, returns the raw value (preserving
// type). Otherwise, substitutes each expression inline and returns a string. A
// non-string template is returned unchanged. Ports evaluate_expression.
func EvaluateExpression(template any, context any) (any, error) {
	s, ok := template.(string)
	if !ok {
		return template, nil
	}

	namespace := buildNamespace(context)

	// Single expression: return typed value.
	if m := exprFullPattern.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return evalSimple(strings.TrimSpace(m[1]), namespace)
	}

	// Multi-expression: string interpolation.
	var firstErr error
	result := exprPattern.ReplaceAllStringFunc(s, func(match string) string {
		if firstErr != nil {
			return ""
		}
		sub := exprPattern.FindStringSubmatch(match)
		val, err := evalSimple(strings.TrimSpace(sub[1]), namespace)
		if err != nil {
			firstErr = err
			return ""
		}
		if val == nil {
			return ""
		}
		return pyStr(val)
	})
	if firstErr != nil {
		return nil, firstErr
	}
	return result, nil
}

// EvaluateCondition evaluates a condition expression and returns a boolean.
// Convenience wrapper around EvaluateExpression that coerces the result to bool.
// Ports evaluate_condition.
func EvaluateCondition(condition any, context any) (bool, error) {
	result, err := EvaluateExpression(condition, context)
	if err != nil {
		return false, err
	}
	// Treat plain "false"/"true" strings as booleans so that condition: "false"
	// (without {{ }}) behaves as expected.
	if s, ok := result.(string); ok {
		switch strings.ToLower(s) {
		case "false":
			return false, nil
		case "true":
			return true, nil
		}
	}
	return truthy(result), nil
}

// -- Python-semantics helpers ---------------------------------------------

// truthy mirrors Python's bool(): nil/false/0/""/empty-collection are falsy.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return rv.Len() > 0
	case reflect.Pointer, reflect.Interface:
		return !rv.IsNil()
	}
	return true
}

// asFloat reports whether v is numeric (int/uint/float kinds, or bool treated as
// 1/0, matching Python where bool is an int subclass) and returns its float64
// value. Strings are not coerced.
func asFloat(v any) (float64, bool) {
	if b, ok := v.(bool); ok {
		if b {
			return 1, true
		}
		return 0, true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	}
	return 0, false
}

// pyEqual mirrors Python's == for the value types this evaluator produces:
// numbers compare across int/float/bool, strings compare to strings, lists and
// dicts compare element-wise, and mismatched types are unequal.
func pyEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if an, aok := asFloat(a); aok {
		if bn, bok := asFloat(b); bok {
			return an == bn
		}
		return false
	}
	if as, ok := a.(string); ok {
		bs, ok := b.(string)
		return ok && as == bs
	}
	if al, ok := a.([]any); ok {
		bl, ok := b.([]any)
		if !ok || len(al) != len(bl) {
			return false
		}
		for i := range al {
			if !pyEqual(al[i], bl[i]) {
				return false
			}
		}
		return true
	}
	if am, ok := asStringMap(a); ok {
		bm, ok := asStringMap(b)
		if !ok || len(am) != len(bm) {
			return false
		}
		for k, v := range am {
			bv, present := bm[k]
			if !present || !pyEqual(v, bv) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

// pyIn mirrors Python's `left in right` for non-nil right: substring for a
// string, membership for a list, key membership for a dict. Other right types
// yield false (Python raises TypeError; we avoid a panic — a deviation).
func pyIn(left, right any) bool {
	switch r := right.(type) {
	case string:
		ls, ok := left.(string)
		if !ok {
			return false
		}
		return strings.Contains(r, ls)
	case []any:
		for _, e := range r {
			if pyEqual(e, left) {
				return true
			}
		}
		return false
	}
	if m, ok := asStringMap(right); ok {
		if ks, ok := left.(string); ok {
			_, present := m[ks]
			return present
		}
		return false
	}
	return false
}

// asStringMap returns v as a map[string]any, handling the common case directly
// and any string-keyed map via reflection.
func asStringMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
		out := make(map[string]any, rv.Len())
		for _, k := range rv.MapKeys() {
			out[k.String()] = rv.MapIndex(k).Interface()
		}
		return out, true
	}
	return nil, false
}

// pyStr mirrors Python's str() for interpolation and join output.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case float32:
		return pyFloat(float64(x))
	case float64:
		return pyFloat(x)
	case []any:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(pyRepr(e))
		}
		sb.WriteByte(']')
		return sb.String()
	case map[string]any:
		// Python dict repr; Go map iteration order is non-deterministic (deviation).
		var sb strings.Builder
		sb.WriteByte('{')
		first := true
		for k, val := range x {
			if !first {
				sb.WriteString(", ")
			}
			first = false
			sb.WriteString(pyRepr(k))
			sb.WriteString(": ")
			sb.WriteString(pyRepr(val))
		}
		sb.WriteByte('}')
		return sb.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10)
	}
	return fmt.Sprintf("%v", v)
}

// pyRepr mirrors Python's repr() as used inside container str(): strings are
// quoted, everything else uses str().
func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return pyReprString(s)
	}
	return pyStr(v)
}

// pyReprString renders a single-quoted Python-style string literal (simplified:
// always single quotes, escaping backslash and single quote).
func pyReprString(s string) string {
	var sb strings.Builder
	sb.WriteByte('\'')
	for _, ch := range s {
		switch ch {
		case '\\':
			sb.WriteString("\\\\")
		case '\'':
			sb.WriteString("\\'")
		default:
			sb.WriteRune(ch)
		}
	}
	sb.WriteByte('\'')
	return sb.String()
}

// pyFloat mirrors Python's str(float). Go's 'g' format agrees with Python below
// 1e16; the integral case gets an explicit ".0".
//
// Deviation: floats in [1e16, 1e21) render with a decimal point in Go but in
// scientific notation in Python.
func pyFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		return s + ".0"
	}
	return s
}

// pyTypeName mirrors Python's type(v).__name__ for the from_json error message.
func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case float32, float64:
		return "float"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return "int"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.Slice, reflect.Array:
		return "list"
	case reflect.Map:
		return "dict"
	}
	return reflect.TypeOf(v).String()
}

// containsStr reports whether list contains s.
func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// toStr returns a string argument as-is, falling back to pyStr for non-strings
// (Python would raise on a non-string filter argument; this avoids a panic).
func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyStr(v)
}
