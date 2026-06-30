// Tests for the port of src/specify_cli/workflows/expressions.py.
package expressions

import (
	"reflect"
	"strings"
	"testing"
)

// fakeContext mirrors the duck-typed StepContext used by the workflow engine.
type fakeContext struct {
	Inputs map[string]any
	Steps  map[string]any
	Item   any
	FanIn  map[string]any
	RunID  string
}

func newCtx() fakeContext {
	return fakeContext{
		Inputs: map[string]any{
			"spec":      "my-spec",
			"count":     int64(3),
			"empty":     "",
			"flag":      true,
			"mode":      "read and write",
			"pipey":     "a|b",
			"tags":      []any{"alpha", "beta"},
			"numstr":    "5",
			"task_list": []any{"first", "second"},
		},
		Steps: map[string]any{
			"plan": map[string]any{
				"output": map[string]any{
					"task_count": int64(7),
					"file":       "plan.md",
				},
			},
			"results": []any{
				map[string]any{"result": map[string]any{"status": "ok"}},
				map[string]any{"result": map[string]any{"status": "fail"}},
			},
		},
		Item:  map[string]any{"name": "widget"},
		FanIn: map[string]any{"total": int64(2)},
		RunID: "abc123",
	}
}

func eval(t *testing.T, tmpl string) any {
	t.Helper()
	v, err := EvaluateExpression(tmpl, newCtx())
	if err != nil {
		t.Fatalf("EvaluateExpression(%q) unexpected error: %v", tmpl, err)
	}
	return v
}

func TestEvaluateExpression(t *testing.T) {
	tests := []struct {
		name string
		tmpl string
		want any
	}{
		// Dot-path access.
		{"dotpath", "{{ inputs.spec }}", "my-spec"},
		{"nested dotpath", "{{ steps.plan.output.file }}", "plan.md"},
		{"dotpath int", "{{ steps.plan.output.task_count }}", int64(7)},
		{"missing path", "{{ steps.nope.x }}", nil},
		{"item", "{{ item.name }}", "widget"},
		{"context run_id", "{{ context.run_id }}", "abc123"},

		// List indexing.
		{"index 0", "{{ inputs.task_list[0] }}", "first"},
		{"index 1", "{{ inputs.task_list[1] }}", "second"},
		{"index oob", "{{ inputs.task_list[9] }}", nil},

		// Literals.
		{"string literal", "{{ 'hello' }}", "hello"},
		{"int literal", "{{ 42 }}", int64(42)},
		{"float literal", "{{ 3.5 }}", 3.5},
		{"true literal", "{{ true }}", true},
		{"false literal", "{{ false }}", false},
		{"none literal", "{{ none }}", nil},
		{"null literal", "{{ null }}", nil},
		{"empty list", "{{ [] }}", []any{}},
		{"list literal", "{{ ['a', 'b'] }}", []any{"a", "b"}},
		{"list with comma in string", "{{ ['a, b', 'c'] }}", []any{"a, b", "c"}},

		// Comparisons.
		{"eq true", "{{ inputs.spec == 'my-spec' }}", true},
		{"eq false", "{{ inputs.spec == 'other' }}", false},
		{"neq", "{{ inputs.spec != 'other' }}", true},
		{"gt", "{{ inputs.count > 2 }}", true},
		{"lt", "{{ inputs.count < 2 }}", false},
		{"gte eq", "{{ inputs.count >= 3 }}", true},
		{"lte", "{{ inputs.count <= 3 }}", true},
		{"numeric string compare", "{{ inputs.numstr > 4 }}", true},
		{"int float eq", "{{ inputs.count == 3.0 }}", true},

		// Boolean operators.
		{"and true", "{{ inputs.flag and inputs.count == 3 }}", true},
		{"and false", "{{ inputs.flag and inputs.count == 9 }}", false},
		{"or true", "{{ inputs.flag or false }}", true},
		{"not", "{{ not inputs.flag }}", false},
		{"precedence or-and", "{{ false or true and true }}", true},
		{"not in precedence", "{{ not 'z' in inputs.spec }}", true},

		// in / not in.
		{"in string", "{{ 'spec' in inputs.spec }}", true},
		{"in list", "{{ 'alpha' in inputs.tags }}", true},
		{"not in list", "{{ 'gamma' not in inputs.tags }}", true},
		{"in list literal", "{{ inputs.spec in ['my-spec', 'x'] }}", true},
		{"in dict key", "{{ 'spec' in inputs }}", true},

		// Operators inside quotes must not split.
		{"and inside quotes", "{{ inputs.mode == 'read and write' }}", true},
		{"pipe inside quotes", "{{ inputs.pipey == 'a|b' }}", true},

		// Filters.
		{"default empty", "{{ inputs.empty | default('fallback') }}", "fallback"},
		{"default present", "{{ inputs.spec | default('fallback') }}", "my-spec"},
		{"default missing", "{{ steps.nope.x | default('fb') }}", "fb"},
		{"default no arg", "{{ inputs.empty | default }}", ""},
		{"join", "{{ inputs.tags | join(', ') }}", "alpha, beta"},
		{"join custom sep", "{{ inputs.tags | join('-') }}", "alpha-beta"},
		{"contains string", "{{ inputs.spec | contains('spec') }}", true},
		{"contains list", "{{ inputs.tags | contains('beta') }}", true},
		{"map attr", "{{ steps.results | map('result.status') }}", []any{"ok", "fail"}},
		{"from_json object", "{{ '{\"a\": 1}' | from_json }}", map[string]any{"a": int64(1)}},
		{"from_json array", "{{ '[1, 2, 3]' | from_json }}", []any{int64(1), int64(2), int64(3)}},
		{"from_json scalar", "{{ '42' | from_json }}", int64(42)},

		// Interpolation. Note: a string that both starts with "{{" and ends with
		// "}}" collapses to a single expression (lazy fullmatch over-captures), so
		// genuine multi-interpolation needs non-brace text at an edge.
		{"interp", "Processed {{ inputs.spec }}", "Processed my-spec"},
		{"interp multi", "v={{ inputs.spec }}-{{ inputs.count }}", "v=my-spec-3"},
		{"interp none empty", "x{{ steps.nope.y }}z", "xz"},
		{"no expr", "plain text", "plain text"},

		// Regex quirk: {{a}}{{b}} collapses to a single expression.
		{"regex collapse", "{{a}}{{b}}", nil},

		// Empty expression.
		{"empty expr", "{{ }}", nil},
		{"empty braces unchanged", "{{}}", "{{}}"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := eval(t, tc.tmpl)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("EvaluateExpression(%q) = %#v, want %#v", tc.tmpl, got, tc.want)
			}
		})
	}
}

func TestEvaluateExpressionNonString(t *testing.T) {
	got, err := EvaluateExpression(123, newCtx())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 123 {
		t.Fatalf("non-string template = %#v, want 123", got)
	}
}

func TestEvaluateCondition(t *testing.T) {
	tests := []struct {
		name string
		cond string
		want bool
	}{
		{"true expr", "{{ inputs.flag }}", true},
		{"comparison", "{{ inputs.count > 5 }}", false},
		{"bare false string", "false", false},
		{"bare true string", "true", true},
		{"bare TRUE string", "TRUE", true},
		{"nonempty string truthy", "something", true},
		{"empty result falsy", "{{ inputs.empty }}", false},
		{"missing falsy", "{{ steps.nope.x }}", false},
		{"in list", "{{ 'alpha' in inputs.tags }}", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvaluateCondition(tc.cond, newCtx())
			if err != nil {
				t.Fatalf("EvaluateCondition(%q) error: %v", tc.cond, err)
			}
			if got != tc.want {
				t.Fatalf("EvaluateCondition(%q) = %v, want %v", tc.cond, got, tc.want)
			}
		})
	}
}

func TestFilterErrors(t *testing.T) {
	tests := []struct {
		name    string
		tmpl    string
		wantMsg string
	}{
		{
			"unknown filter",
			"{{ inputs.spec | upper }}",
			"unknown filter 'upper': " + filterExpectedMsg + " (got '| upper')",
		},
		{
			"join no arg unsupported form",
			"{{ inputs.tags | join }}",
			"filter 'join' used in an unsupported form (got '| join'): " + filterExpectedMsg,
		},
		{
			"from_json with args",
			"{{ inputs.spec | from_json('x') }}",
			"from_json: expected '| from_json' with no arguments or trailing tokens, got '| from_json('x')'",
		},
		{
			"from_json non-string",
			"{{ inputs.count | from_json }}",
			"from_json: expected a JSON string, got int",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := EvaluateExpression(tc.tmpl, newCtx())
			if err == nil {
				t.Fatalf("EvaluateExpression(%q) expected error, got nil", tc.tmpl)
			}
			if err.Error() != tc.wantMsg {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestFromJSONInvalidPrefix(t *testing.T) {
	// The Go encoding/json error suffix cannot match Python's; assert prefix only.
	ctx := fakeContext{Inputs: map[string]any{"bad": "{not json"}}
	_, err := EvaluateExpression("{{ inputs.bad | from_json }}", ctx)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.HasPrefix(err.Error(), "from_json: invalid JSON:") {
		t.Fatalf("error = %q, want prefix %q", err.Error(), "from_json: invalid JSON:")
	}
}

func TestFromJSONTrailingData(t *testing.T) {
	ctx := fakeContext{Inputs: map[string]any{
		"two": "1 2",
		"ws":  " [1] ",
	}}
	// Trailing data → error.
	if _, err := EvaluateExpression("{{ inputs.two | from_json }}", ctx); err == nil {
		t.Fatal("expected error for trailing data '1 2'")
	}
	// Surrounding whitespace → success.
	got, err := EvaluateExpression("{{ inputs.ws | from_json }}", ctx)
	if err != nil {
		t.Fatalf("unexpected error for ' [1] ': %v", err)
	}
	if !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("from_json(' [1] ') = %#v, want [1]", got)
	}
}

func TestNotInVsNotPrefix(t *testing.T) {
	ctx := newCtx()
	// "a not in b": the not-in operator.
	got, err := EvaluateExpression("{{ 'gamma' not in inputs.tags }}", ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != true {
		t.Fatalf("not in = %v, want true", got)
	}
	// "not x in y" parses as not (x in y).
	got, err = EvaluateExpression("{{ not 'alpha' in inputs.tags }}", ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != false {
		t.Fatalf("not (in) = %v, want false", got)
	}
}

func TestComparisonPrecedence(t *testing.T) {
	// "a == b >= c": == is checked first, right side recurses into >=.
	ctx := fakeContext{Inputs: map[string]any{"x": true}}
	got, err := EvaluateExpression("{{ inputs.x == 5 >= 3 }}", ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 5 >= 3 → true; inputs.x == true → true.
	if got != true {
		t.Fatalf("got %v, want true", got)
	}
}

func TestContextAsMap(t *testing.T) {
	// buildNamespace also accepts a plain map[string]any context.
	ctx := map[string]any{
		"inputs": map[string]any{"name": "frommap"},
		"run_id": "rid",
	}
	got, err := EvaluateExpression("id={{ inputs.name }}-{{ context.run_id }}", ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != "id=frommap-rid" {
		t.Fatalf("got %v, want id=frommap-rid", got)
	}
}

func TestRunIDFallback(t *testing.T) {
	// No run_id → empty string.
	got, err := EvaluateExpression("{{ context.run_id }}", fakeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("run_id fallback = %#v, want empty string", got)
	}
}

func TestTruthy(t *testing.T) {
	cases := []struct {
		v    any
		want bool
	}{
		{nil, false},
		{false, false},
		{true, true},
		{0, false},
		{1, true},
		{int64(0), false},
		{0.0, false},
		{1.5, true},
		{"", false},
		{"x", true},
		{[]any{}, false},
		{[]any{1}, true},
		{map[string]any{}, false},
		{map[string]any{"a": 1}, true},
	}
	for _, c := range cases {
		if got := truthy(c.v); got != c.want {
			t.Errorf("truthy(%#v) = %v, want %v", c.v, got, c.want)
		}
	}
}

func TestPyStr(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{nil, "None"},
		{true, "True"},
		{false, "False"},
		{int64(5), "5"},
		{2.0, "2.0"},
		{1.5, "1.5"},
		{100.0, "100.0"},
		{"hi", "hi"},
		{[]any{int64(1), "a"}, "[1, 'a']"},
	}
	for _, c := range cases {
		if got := pyStr(c.v); got != c.want {
			t.Errorf("pyStr(%#v) = %q, want %q", c.v, got, c.want)
		}
	}
}
