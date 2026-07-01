package pyyaml

import "testing"

// mkMap builds a *Map from ordered key/value pairs.
func mkMap(pairs ...any) *Map {
	m := NewMap()
	for i := 0; i+1 < len(pairs); i += 2 {
		m.Set(pairs[i].(string), pairs[i+1])
	}
	return m
}

func TestSafeDump(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{
			name:  "flat map ordered",
			value: mkMap("b", "one", "a", "two"),
			want:  "b: one\na: two\n",
		},
		{
			name:  "nested map indents plus two",
			value: mkMap("settings", mkMap("auto_execute_hooks", true)),
			want:  "settings:\n  auto_execute_hooks: true\n",
		},
		{
			name:  "sequence of scalars unindented dashes",
			value: mkMap("installed", []any{"git", "bug"}),
			want:  "installed:\n- git\n- bug\n",
		},
		{
			name: "sequence of maps unindented aligned keys",
			value: mkMap("items", []any{
				mkMap("extension", "git", "command", "speckit.git.initialize"),
				mkMap("extension", "bug", "command", "speckit.bug.report"),
			}),
			want: "items:\n" +
				"- extension: git\n" +
				"  command: speckit.git.initialize\n" +
				"- extension: bug\n" +
				"  command: speckit.bug.report\n",
		},
		{
			name:  "null bool int values",
			value: mkMap("n", nil, "t", true, "f", false, "i", 10, "big", int64(42)),
			want:  "n: null\nt: true\nf: false\ni: 10\nbig: 42\n",
		},
		{
			name:  "empty string single quoted",
			value: mkMap("k", ""),
			want:  "k: ''\n",
		},
		{
			name:  "string resolving to bool is quoted",
			value: mkMap("k", "true"),
			want:  "k: 'true'\n",
		},
		{
			name:  "string resolving to int is quoted",
			value: mkMap("k", "10"),
			want:  "k: '10'\n",
		},
		{
			name:  "string with leading special char is quoted",
			value: mkMap("k", "@handle"),
			want:  "k: '@handle'\n",
		},
		{
			name:  "colon space forces quoting",
			value: mkMap("k", "a: b"),
			want:  "k: 'a: b'\n",
		},
		{
			name:  "empty mapping flow style",
			value: mkMap("hooks", NewMap()),
			want:  "hooks: {}\n",
		},
		{
			name:  "empty sequence flow style",
			value: mkMap("installed", []any{}),
			want:  "installed: []\n",
		},
		{
			name:  "unicode emitted raw with allow_unicode",
			value: mkMap("k", "café"),
			want:  "k: café\n",
		},
		{
			name: "golden installed and hooks shape",
			value: mkMap(
				"installed", []any{"git"},
				"settings", mkMap("auto_execute_hooks", true),
				"hooks", mkMap("before_constitution", []any{
					mkMap(
						"extension", "git",
						"command", "speckit.git.initialize",
						"enabled", true,
						"optional", false,
						"priority", 10,
						"prompt", "Execute speckit.git.initialize?",
						"description", "Initialize Git repository before constitution setup",
						"condition", nil,
					),
				}),
			),
			want: "installed:\n" +
				"- git\n" +
				"settings:\n" +
				"  auto_execute_hooks: true\n" +
				"hooks:\n" +
				"  before_constitution:\n" +
				"  - extension: git\n" +
				"    command: speckit.git.initialize\n" +
				"    enabled: true\n" +
				"    optional: false\n" +
				"    priority: 10\n" +
				"    prompt: Execute speckit.git.initialize?\n" +
				"    description: Initialize Git repository before constitution setup\n" +
				"    condition: null\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SafeDump(tc.value)
			if err != nil {
				t.Fatalf("SafeDump error: %v", err)
			}
			if got != tc.want {
				t.Errorf("SafeDump mismatch\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestMapOrderPreserved(t *testing.T) {
	m := NewMap()
	m.Set("z", 1)
	m.Set("a", 2)
	m.Set("m", 3)
	m.Set("a", 4) // update keeps position
	got, _ := SafeDump(m)
	want := "z: 1\na: 4\nm: 3\n"
	if got != want {
		t.Errorf("order not preserved: got %q want %q", got, want)
	}
}
