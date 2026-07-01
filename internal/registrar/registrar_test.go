package registrar

import (
	"reflect"
	"testing"
)

// TestRewriteProjectRelativePaths checks the path-rewrite rules against
// reference outputs produced by the Python
// CommandRegistrar.rewrite_project_relative_paths.
func TestRewriteProjectRelativePaths(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"See scripts/foo.sh and templates/bar and memory/x",
			"See .specify/scripts/foo.sh and .specify/templates/bar and .specify/memory/x",
		},
		{
			"`scripts/a.sh` (templates/b) normal",
			"`.specify/scripts/a.sh` (.specify/templates/b) normal",
		},
		{
			"../../scripts/setup.sh --json",
			".specify/scripts/setup.sh --json",
		},
		{
			// Extension-local paths must remain intact.
			".specify/extensions/ext/scripts/keep.sh",
			".specify/extensions/ext/scripts/keep.sh",
		},
		{
			"./scripts/run and /scripts/abs",
			".specify/scripts/run and .specify/scripts/abs",
		},
		{
			"scripts/setup.sh then scripts/setup.sh",
			".specify/scripts/setup.sh then .specify/scripts/setup.sh",
		},
		{"", ""},
	}
	for _, c := range cases {
		if got := RewriteProjectRelativePaths(c.in); got != c.want {
			t.Errorf("RewriteProjectRelativePaths(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestParseFrontmatter checks parse against Python's parse_frontmatter for
// frontmatter presence, non-dict scalars, and missing delimiters.
func TestParseFrontmatter(t *testing.T) {
	content := "---\ndescription: Hello\nscripts:\n  sh: scripts/bash/x.sh --json\n  ps: scripts/powershell/x.ps1 -Json\n---\nBody here\nmore"
	fm, body := ParseFrontmatter(content)
	want := map[string]any{
		"description": "Hello",
		"scripts": map[string]any{
			"sh": "scripts/bash/x.sh --json",
			"ps": "scripts/powershell/x.ps1 -Json",
		},
	}
	if !reflect.DeepEqual(fm, want) {
		t.Errorf("ParseFrontmatter fm = %#v, want %#v", fm, want)
	}
	if body != "Body here\nmore" {
		t.Errorf("ParseFrontmatter body = %q, want %q", body, "Body here\nmore")
	}

	// No frontmatter → empty map, unchanged content.
	fm, body = ParseFrontmatter("no frontmatter here")
	if len(fm) != 0 || body != "no frontmatter here" {
		t.Errorf("no-frontmatter case: fm=%#v body=%q", fm, body)
	}

	// Scalar (non-dict) frontmatter → empty map.
	fm, body = ParseFrontmatter("---\nnot a dict scalar\n---\nbody")
	if len(fm) != 0 || body != "body" {
		t.Errorf("scalar-frontmatter case: fm=%#v body=%q", fm, body)
	}

	// Empty frontmatter block → empty map.
	fm, body = ParseFrontmatter("---\n---\nempty fm")
	if len(fm) != 0 || body != "empty fm" {
		t.Errorf("empty-frontmatter case: fm=%#v body=%q", fm, body)
	}

	// Missing second delimiter → empty map, unchanged content.
	fm, body = ParseFrontmatter("---\ndescription: x")
	if len(fm) != 0 || body != "---\ndescription: x" {
		t.Errorf("missing-delimiter case: fm=%#v body=%q", fm, body)
	}
}

// TestRenderFrontmatter checks that ordered frontmatter renders byte-identically
// to Python's render_frontmatter for scalar + nested-mapping frontmatter, and
// that empty frontmatter renders as "".
func TestRenderFrontmatter(t *testing.T) {
	fm, _ := parseFrontmatterNode("---\ndescription: Hello\nscripts:\n  sh: scripts/bash/x.sh --json\n  ps: scripts/powershell/x.ps1 -Json\n---\nBody")
	got := RenderFrontmatter(fm)
	want := "---\ndescription: Hello\nscripts:\n  sh: scripts/bash/x.sh --json\n  ps: scripts/powershell/x.ps1 -Json\n---\n"
	if got != want {
		t.Errorf("RenderFrontmatter = %q, want %q", got, want)
	}

	// Key order is preserved (name before description).
	ordered := NewOrderedMap()
	ordered.Set("name", "speckit-plan")
	ordered.Set("description", "Plan things")
	got = RenderFrontmatter(ordered)
	want = "---\nname: speckit-plan\ndescription: Plan things\n---\n"
	if got != want {
		t.Errorf("RenderFrontmatter ordered = %q, want %q", got, want)
	}

	// Empty renders as "".
	if got := RenderFrontmatter(NewOrderedMap()); got != "" {
		t.Errorf("RenderFrontmatter(empty) = %q, want \"\"", got)
	}
	if got := RenderFrontmatter(nil); got != "" {
		t.Errorf("RenderFrontmatter(nil) = %q, want \"\"", got)
	}
	if got := RenderFrontmatter(map[string]any{}); got != "" {
		t.Errorf("RenderFrontmatter(empty map) = %q, want \"\"", got)
	}
}

// TestParseRenderRoundTrip parses then renders and confirms the frontmatter
// block is reproduced for order-preserving input.
func TestParseRenderRoundTrip(t *testing.T) {
	src := "---\ndescription: Hello\nscripts:\n  sh: a.sh\n  ps: a.ps1\n---\n\nbody text"
	fm, body := parseFrontmatterNode(src)
	if body != "body text" {
		t.Fatalf("body = %q", body)
	}
	rendered := RenderFrontmatter(fm)
	fm2, _ := parseFrontmatterNode(rendered + "\n" + body)
	if !reflect.DeepEqual(fm.toMap(), fm2.toMap()) {
		t.Errorf("round-trip mismatch: %#v vs %#v", fm.toMap(), fm2.toMap())
	}
}

func TestBuildSkillFrontmatterOrder(t *testing.T) {
	fm := BuildSkillFrontmatter("claude", "speckit-plan", "Plan the work", "core:commands/plan.md")
	got := RenderFrontmatter(fm)
	want := "---\nname: speckit-plan\ndescription: Plan the work\ncompatibility: Requires spec-kit project structure with .specify/ directory\nmetadata:\n  author: github-spec-kit\n  source: core:commands/plan.md\n---\n"
	if got != want {
		t.Errorf("BuildSkillFrontmatter render =\n%q\nwant\n%q", got, want)
	}
}

func TestHyphenateBodyRefs(t *testing.T) {
	in := "Run /speckit.git.commit then speckit.plan and plain text."
	want := "Run /speckit-git-commit then speckit-plan and plain text."
	if got := hyphenateBodyRefs(in); got != want {
		t.Errorf("hyphenateBodyRefs = %q, want %q", got, want)
	}
}

func TestResolveCommandRefs(t *testing.T) {
	in := "See __SPECKIT_COMMAND_PLAN__ and __SPECKIT_COMMAND_GIT_COMMIT__."
	if got := resolveCommandRefs(in, "."); got != "See /speckit.plan and /speckit.git.commit." {
		t.Errorf("dot separator = %q", got)
	}
	if got := resolveCommandRefs(in, "-"); got != "See /speckit-plan and /speckit-git-commit." {
		t.Errorf("hyphen separator = %q", got)
	}
}

func TestHumanTitle(t *testing.T) {
	cases := map[string]string{
		"speckit.git.commit": "Git Commit",
		"plan":               "Plan",
		"sync-status":        "Sync Status",
		"foo_bar":            "Foo Bar",
	}
	for in, want := range cases {
		if got := humanTitle(in); got != want {
			t.Errorf("humanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestComputeOutputName(t *testing.T) {
	r := NewCommandRegistrar()
	claude := r.configs["claude"] // SKILL.md agent
	if got := computeOutputName("claude", "speckit.git.commit", claude); got != "speckit-git-commit" {
		t.Errorf("skill output name = %q, want speckit-git-commit", got)
	}
	amp := r.configs["amp"] // plain markdown, no format_name
	if got := computeOutputName("amp", "speckit.plan", amp); got != "speckit.plan" {
		t.Errorf("markdown output name = %q, want speckit.plan", got)
	}
	forge := r.configs["forge"] // format_name hyphenates
	if got := computeOutputName("forge", "speckit.plan", forge); got != "speckit-plan" {
		t.Errorf("forge output name = %q, want speckit-plan", got)
	}
}
