// This file ports base.YamlIntegration — the concrete base for YAML recipe
// format integrations (Goose).
package integrations

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

// YamlIntegration ports base.YamlIntegration. It inherits Base.BuildExecArgs
// (nil) — the Python class does not override build_exec_args.
type YamlIntegration struct {
	Base
}

// CommandFilename ports YamlIntegration.command_filename: “.yaml“ extension.
func (yi *YamlIntegration) CommandFilename(stem string) string {
	return "speckit." + stem + ".yaml"
}

// yamlExtractFrontmatter ports YamlIntegration._extract_frontmatter.
func yamlExtractFrontmatter(content string) map[string]any {
	if !strings.HasPrefix(content, "---") {
		return map[string]any{}
	}
	lines := splitKeepends(content)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return map[string]any{}
	}
	frontmatterEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r\n") == "---" {
			frontmatterEnd = i
			break
		}
	}
	if frontmatterEnd == -1 {
		return map[string]any{}
	}
	frontmatterText := strings.Join(lines[1:frontmatterEnd], "")
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(frontmatterText), &fm); err != nil {
		return map[string]any{}
	}
	if fm == nil {
		return map[string]any{}
	}
	return fm
}

// humanTitle ports YamlIntegration._human_title.
func humanTitle(identifier string) string {
	text := strings.TrimPrefix(identifier, "speckit.")
	text = strings.NewReplacer(".", " ", "-", " ", "_", " ").Replace(text)
	return pyTitle(text)
}

// pyTitle mimics Python str.title(): first letter of every run of cased
// characters is upper-cased, the rest lower-cased.
func pyTitle(s string) string {
	out := make([]rune, 0, len(s))
	prevCased := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			if prevCased {
				out = append(out, unicode.ToLower(r))
			} else {
				out = append(out, unicode.ToUpper(r))
			}
			prevCased = true
		} else {
			out = append(out, r)
			prevCased = false
		}
	}
	return string(out)
}

// renderYaml ports YamlIntegration._render_yaml. The header is emitted by
// renderYamlHeader (a PyYAML-compatible emitter, see pyyaml.go); the body is
// indented two spaces as a literal block scalar.
func renderYaml(title, description, body, sourceID string) string {
	headerYAML := renderYamlHeader(title, description)

	bodyLines := strings.Split(body, "\n")
	for i, line := range bodyLines {
		bodyLines[i] = "  " + line
	}
	indented := strings.Join(bodyLines, "\n")

	lines := []string{
		headerYAML,
		"prompt: |",
		indented,
		"",
		"# Source: " + sourceID,
	}
	return strings.Join(lines, "\n") + "\n"
}

// Setup ports YamlIntegration.setup.
func (yi *YamlIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := yi.CommandsDest(root)
	if err != nil {
		return nil, err
	}
	destResolved, err := resolveProjectRootChecks(root, dest, "Integration", m)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destResolved, 0o777); err != nil {
		return nil, err
	}

	scriptType := opts.ScriptType
	if scriptType == "" {
		scriptType = "sh"
	}
	argPlaceholder := yi.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "{{args}}"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		fm := yamlExtractFrontmatter(string(raw))

		description := coerceYamlStr(fm["description"], fmHas(fm, "description"))

		var title string
		tv := fmGetOr(fm, "title", "")
		if pyFalsy(tv) {
			tv = fmGetOr(fm, "name", "")
		}
		title = coerceYamlStr(tv, true)
		if title == "" {
			title = humanTitle(stemOf(name))
		}

		processed := ProcessTemplate(string(raw), yi.Info.Key, scriptType, argPlaceholder, ".")
		_, body := splitFrontmatter(processed)
		yamlContent := renderYaml(title, description, body, "templates/commands/"+name)
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(yamlContent, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}
	return created, nil
}

// coerceYamlStr ports “description = str(x) if x is not None else ""“ after a
// “fm.get(key, "")“: a string is returned as-is; a present non-string value
// is stringified; a missing/None value yields "".
func coerceYamlStr(v any, present bool) string {
	if !present || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func fmHas(fm map[string]any, key string) bool {
	_, ok := fm[key]
	return ok
}

func fmGetOr(fm map[string]any, key string, def any) any {
	if v, ok := fm[key]; ok {
		return v
	}
	return def
}

// pyFalsy mimics Python truthiness for the “title or name“ fallback.
func pyFalsy(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case bool:
		return !x
	case int:
		return x == 0
	default:
		return false
	}
}
