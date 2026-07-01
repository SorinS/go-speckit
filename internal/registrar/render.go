// This file ports the rendering and text-transformation helpers of
// CommandRegistrar: rewrite_project_relative_paths, the frontmatter/body
// hyphenation helpers, the argument-placeholder conversion, the four render_*
// command formatters and their helpers (_render_basic_toml_string,
// build_skill_frontmatter, apply_argument_hint, resolve_skill_placeholders,
// _compute_output_name), plus the YamlIntegration helpers (_human_title,
// _render_yaml, _build_yaml_header) and IntegrationBase.resolve_command_refs
// ported locally (base.py) so the registrar has no dependency cycle back into
// the integration classes.

package registrar

import (
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"

	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/util"
)

var (
	reMemoryRef    = regexp.MustCompile("(^|[\\s`\"'(])(?:\\.?/)?memory/")
	reScriptsRef   = regexp.MustCompile("(^|[\\s`\"'(])(?:\\.?/)?scripts/")
	reTemplatesRef = regexp.MustCompile("(^|[\\s`\"'(])(?:\\.?/)?templates/")
	reSpeckitRef   = regexp.MustCompile(`\bspeckit\.[A-Za-z0-9\-_]+(?:\.[A-Za-z0-9\-_]+)*\b`)
	reCommandRef   = regexp.MustCompile(`__SPECKIT_COMMAND_([A-Z][A-Z0-9_]*)__`)
)

// RewriteProjectRelativePaths rewrites repo-relative paths to their generated
// project locations. Ports CommandRegistrar.rewrite_project_relative_paths.
func RewriteProjectRelativePaths(text string) string {
	if text == "" {
		return text
	}

	for _, pair := range [][2]string{
		{"../../memory/", ".specify/memory/"},
		{"../../scripts/", ".specify/scripts/"},
		{"../../templates/", ".specify/templates/"},
	} {
		text = strings.ReplaceAll(text, pair[0], pair[1])
	}

	// Only rewrite top-level style references so extension-local paths like
	// ".specify/extensions/<ext>/scripts/..." remain intact.
	text = reMemoryRef.ReplaceAllString(text, "${1}.specify/memory/")
	text = reScriptsRef.ReplaceAllString(text, "${1}.specify/scripts/")
	text = reTemplatesRef.ReplaceAllString(text, "${1}.specify/templates/")

	text = strings.ReplaceAll(text, ".specify/.specify/", ".specify/")
	text = strings.ReplaceAll(text, ".specify.specify/", ".specify/")
	return text
}

// hyphenateBodyRefs hyphenates dotted speckit references in body text.
// Ports CommandRegistrar._hyphenate_body_refs.
func hyphenateBodyRefs(body string) string {
	return reSpeckitRef.ReplaceAllStringFunc(body, func(m string) string {
		return strings.ReplaceAll(m, ".", "-")
	})
}

// hyphenateFrontmatterRefs recursively hyphenates dotted speckit references in
// frontmatter values. Ports CommandRegistrar._hyphenate_frontmatter_refs.
func hyphenateFrontmatterRefs(val any) any {
	switch t := val.(type) {
	case *OrderedMap:
		nm := NewOrderedMap()
		for _, k := range t.keys {
			nm.Set(k, hyphenateFrontmatterRefs(t.vals[k]))
		}
		return nm
	case []any:
		na := make([]any, len(t))
		for i := range t {
			na[i] = hyphenateFrontmatterRefs(t[i])
		}
		return na
	case string:
		return hyphenateBodyRefs(t)
	default:
		return val
	}
}

// resolveCommandRefs replaces __SPECKIT_COMMAND_<NAME>__ placeholders with
// invocation strings joined by separator. Ports
// IntegrationBase.resolve_command_refs (base.py).
func resolveCommandRefs(content, separator string) string {
	return reCommandRef.ReplaceAllStringFunc(content, func(m string) string {
		sub := reCommandRef.FindStringSubmatch(m)
		name := strings.ToLower(sub[1])
		name = strings.ReplaceAll(name, "_", separator)
		return "/speckit" + separator + name
	})
}

// convertArgumentPlaceholder converts argument placeholder format.
// Ports CommandRegistrar._convert_argument_placeholder.
func convertArgumentPlaceholder(content, from, to string) string {
	return strings.ReplaceAll(content, from, to)
}

// RenderMarkdownCommand renders a command in Markdown format. Ports
// CommandRegistrar.render_markdown_command. A nil contextNote requests the
// default "\n<!-- Source: {source_id} -->\n".
func (r *CommandRegistrar) RenderMarkdownCommand(frontmatter *OrderedMap, body, sourceID string, contextNote *string) string {
	note := ""
	if contextNote == nil {
		note = fmt.Sprintf("\n<!-- Source: %s -->\n", sourceID)
	} else {
		note = *contextNote
	}
	return RenderFrontmatter(frontmatter) + "\n" + note + body
}

// RenderTomlCommand renders a command in TOML format. Ports
// CommandRegistrar.render_toml_command.
func (r *CommandRegistrar) RenderTomlCommand(frontmatter *OrderedMap, body, sourceID string) string {
	var lines []string

	if v, ok := frontmatter.Get("description"); ok {
		lines = append(lines, "description = "+renderBasicTomlString(scalarToString(v)))
		lines = append(lines, "")
	}

	lines = append(lines, "# Source: "+sourceID)
	lines = append(lines, "")

	// Prefer multiline forms, then fall back to escaped basic string. A
	// multiline basic string processes backslash escapes, so a body with a
	// backslash routes to the literal form or the escaped basic string.
	if !strings.Contains(body, `"""`) && !strings.Contains(body, `\`) {
		lines = append(lines, `prompt = """`, body, `"""`)
	} else if !strings.Contains(body, `'''`) {
		lines = append(lines, "prompt = '''", body, "'''")
	} else {
		lines = append(lines, "prompt = "+renderBasicTomlString(body))
	}

	return strings.Join(lines, "\n")
}

// renderBasicTomlString renders value as a TOML basic string literal.
// Ports CommandRegistrar._render_basic_toml_string.
func renderBasicTomlString(value string) string {
	escaped := value
	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, "\n", `\n`)
	escaped = strings.ReplaceAll(escaped, "\r", `\r`)
	escaped = strings.ReplaceAll(escaped, "\t", `\t`)
	return `"` + escaped + `"`
}

// RenderYamlCommand renders a command in Goose YAML recipe format. Ports
// CommandRegistrar.render_yaml_command.
func (r *CommandRegistrar) RenderYamlCommand(frontmatter *OrderedMap, body, sourceID, cmdName string) string {
	titleVal := frontmatter.GetOr("title", "")
	if isFalsy(titleVal) {
		titleVal = frontmatter.GetOr("name", "")
	}
	title := ""
	if s, ok := titleVal.(string); ok {
		title = s
	} else if titleVal != nil {
		title = fmt.Sprint(titleVal)
	}
	if title == "" && cmdName != "" {
		title = humanTitle(cmdName)
	}
	if title == "" && sourceID != "" {
		title = humanTitle(pathStem(sourceID))
	}
	if title == "" {
		title = "Command"
	}

	description := ""
	descVal := frontmatter.GetOr("description", "")
	if s, ok := descVal.(string); ok {
		description = s
	} else if descVal != nil {
		description = fmt.Sprint(descVal)
	}

	return renderYaml(title, description, body, sourceID)
}

// RenderSkillCommand renders a command override as a SKILL.md file. Ports
// CommandRegistrar.render_skill_command.
func (r *CommandRegistrar) RenderSkillCommand(agentName, skillName string, frontmatter *OrderedMap, body, sourceID, sourceFile, projectRoot string) string {
	if frontmatter == nil {
		frontmatter = NewOrderedMap()
	}

	cfg := r.configs[agentName]
	if cfg != nil && cfg.Extension == "/SKILL.md" {
		body = ResolveSkillPlaceholders(agentName, frontmatter, body, projectRoot)
	}

	var description any = "Spec-kit workflow command: " + skillName
	if v, ok := frontmatter.Get("description"); ok {
		description = v
	}
	skillFrontmatter := BuildSkillFrontmatter(agentName, skillName, description, sourceID+":"+sourceFile)
	return RenderFrontmatter(skillFrontmatter) + "\n" + body
}

// BuildSkillFrontmatter builds the consistent SKILL.md frontmatter used across
// all skill generators. Ports CommandRegistrar.build_skill_frontmatter. The
// agentName parameter mirrors the Python signature but is unused.
func BuildSkillFrontmatter(agentName, skillName string, description any, source string) *OrderedMap {
	fm := NewOrderedMap()
	fm.Set("name", skillName)
	fm.Set("description", description)
	fm.Set("compatibility", "Requires spec-kit project structure with .specify/ directory")
	metadata := NewOrderedMap()
	metadata.Set("author", "github-spec-kit")
	metadata.Set("source", source)
	fm.Set("metadata", metadata)
	return fm
}

// ApplyArgumentHint carries a command's argument-hint into its generated skill
// frontmatter. Ports CommandRegistrar.apply_argument_hint. In Python the third
// argument is the integration object and the key is copied only when
// hasattr(integration, "inject_argument_hint"); supportsArgumentHint models
// that predicate (true only for Claude).
func ApplyArgumentHint(sourceFrontmatter, skillFrontmatter *OrderedMap, supportsArgumentHint bool) {
	if sourceFrontmatter == nil || skillFrontmatter == nil {
		return
	}
	argumentHint, ok := sourceFrontmatter.Get("argument-hint")
	if !ok || isFalsy(argumentHint) {
		return
	}
	if supportsArgumentHint {
		skillFrontmatter.Set("argument-hint", fmt.Sprint(argumentHint))
	}
}

// ResolveSkillPlaceholders resolves script placeholders for skills-backed
// agents. Ports CommandRegistrar.resolve_skill_placeholders.
func ResolveSkillPlaceholders(agentName string, frontmatter *OrderedMap, body, projectRoot string) string {
	if frontmatter == nil {
		frontmatter = NewOrderedMap()
	}

	var scripts *OrderedMap
	if v, ok := frontmatter.Get("scripts"); ok {
		if om, ok := v.(*OrderedMap); ok {
			scripts = om
		}
	}
	if scripts == nil {
		scripts = NewOrderedMap()
	}

	initOpts := initoptions.LoadInitOptions(projectRoot)

	scriptVariant := ""
	if v, ok := initOpts["script"]; ok {
		if s, ok := v.(string); ok && (s == "sh" || s == "ps") {
			scriptVariant = s
		}
	}

	if scriptVariant == "" {
		var fallbackOrder []string
		defaultVariant := "sh"
		if strings.HasPrefix(strings.ToLower(runtime.GOOS), "win") {
			defaultVariant = "ps"
		}
		secondaryVariant := "sh"
		if defaultVariant == "sh" {
			secondaryVariant = "ps"
		}
		if scripts.Has(defaultVariant) {
			fallbackOrder = append(fallbackOrder, defaultVariant)
		}
		if scripts.Has(secondaryVariant) {
			fallbackOrder = append(fallbackOrder, secondaryVariant)
		}
		for _, key := range scripts.Keys() {
			if !containsStr(fallbackOrder, key) {
				fallbackOrder = append(fallbackOrder, key)
			}
		}
		if len(fallbackOrder) > 0 {
			scriptVariant = fallbackOrder[0]
		}
	}

	scriptCommand := ""
	if scriptVariant != "" {
		if v, ok := scripts.Get(scriptVariant); ok {
			if s, ok := v.(string); ok {
				scriptCommand = s
			}
		}
	}
	if scriptCommand != "" {
		scriptCommand = strings.ReplaceAll(scriptCommand, "{ARGS}", "$ARGUMENTS")
		body = strings.ReplaceAll(body, "{SCRIPT}", scriptCommand)
	}

	body = strings.ReplaceAll(body, "{ARGS}", "$ARGUMENTS")
	body = strings.ReplaceAll(body, "__AGENT__", agentName)

	return RewriteProjectRelativePaths(body)
}

// computeOutputName computes the on-disk command or skill name for an agent.
// Ports CommandRegistrar._compute_output_name.
func computeOutputName(agentName, cmdName string, cfg *agentConfig) string {
	if cfg.Extension != "/SKILL.md" {
		if cfg.FormatName != nil {
			return cfg.FormatName(cmdName)
		}
		return cmdName
	}

	short := cmdName
	if strings.HasPrefix(short, "speckit.") {
		short = short[len("speckit."):]
	}
	short = strings.ReplaceAll(short, ".", "-")
	return "speckit-" + short
}

// -- YamlIntegration helpers (ported from integrations/base.py) --------------

// humanTitle converts an identifier to a human-readable title. Ports
// YamlIntegration._human_title.
func humanTitle(identifier string) string {
	text := identifier
	if strings.HasPrefix(text, "speckit.") {
		text = text[len("speckit."):]
	}
	text = strings.ReplaceAll(text, ".", " ")
	text = strings.ReplaceAll(text, "-", " ")
	text = strings.ReplaceAll(text, "_", " ")
	return pyTitle(text)
}

// buildYamlHeader builds the base YAML recipe header. Ports
// YamlIntegration._build_yaml_header.
func buildYamlHeader(title, description string) *OrderedMap {
	header := NewOrderedMap()
	header.Set("version", "1.0.0")
	header.Set("title", title)
	header.Set("description", description)

	author := NewOrderedMap()
	author.Set("contact", "spec-kit")
	header.Set("author", author)

	param := NewOrderedMap()
	param.Set("key", "args")
	param.Set("input_type", "string")
	param.Set("requirement", "optional")
	param.Set("default", "")
	param.Set("description", "User input passed to the command.")
	header.Set("parameters", []any{param})

	ext := NewOrderedMap()
	ext.Set("type", "builtin")
	ext.Set("name", "developer")
	header.Set("extensions", []any{ext})

	header.Set("activities", []any{"Spec-Driven Development"})
	return header
}

// renderYaml renders a YAML recipe file from title, description, and body.
// Ports YamlIntegration._render_yaml.
func renderYaml(title, description, body, sourceID string) string {
	header := buildYamlHeader(title, description)
	headerYaml := util.DumpFrontmatter(header)

	bodyLines := strings.Split(body, "\n")
	for i, line := range bodyLines {
		bodyLines[i] = "  " + line
	}
	indented := strings.Join(bodyLines, "\n")

	lines := []string{
		headerYaml,
		"prompt: |",
		indented,
		"",
		"# Source: " + sourceID,
	}
	return strings.Join(lines, "\n") + "\n"
}

// -- small helpers -----------------------------------------------------------

// pyTitle mirrors Python str.title(): each maximal run of letters is
// capitalized on its first letter and lowercased thereafter; non-letters reset
// the run.
func pyTitle(s string) string {
	var b strings.Builder
	prevCased := false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r):
			if prevCased {
				b.WriteRune(unicode.ToLower(r))
			} else {
				b.WriteRune(unicode.ToUpper(r))
			}
			prevCased = true
		default:
			b.WriteRune(r)
			prevCased = false
		}
	}
	return b.String()
}

func isFalsy(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case int:
		return t == 0
	case int64:
		return t == 0
	case float64:
		return t == 0
	case []any:
		return len(t) == 0
	case *OrderedMap:
		return t.Len() == 0
	default:
		return false
	}
}

func scalarToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func pathStem(p string) string {
	base := filepath.Base(p)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
