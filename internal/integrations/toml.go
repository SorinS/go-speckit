// This file ports base.TomlIntegration — the concrete base for TOML-format
// integrations (Gemini, Tabnine).
package integrations

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

// TomlIntegration ports base.TomlIntegration.
type TomlIntegration struct {
	Base
}

// CommandFilename ports TomlIntegration.command_filename: “.toml“ extension.
func (ti *TomlIntegration) CommandFilename(stem string) string {
	return "speckit." + stem + ".toml"
}

// BuildExecArgs ports TomlIntegration.build_exec_args (uses “-m“ for model).
func (ti *TomlIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	if !ti.Info.Config.RequiresCLI {
		return nil
	}
	args := []string{ti.resolveExecutable(), "-p", prompt}
	args = ti.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "-m", model)
	}
	if outputJSON {
		args = append(args, "--output-format", "json")
	}
	return args
}

// tomlExtractDescription ports TomlIntegration._extract_description.
func tomlExtractDescription(content string) string {
	frontmatterText, _ := splitFrontmatter(content)
	if frontmatterText == "" {
		return ""
	}
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(frontmatterText), &fm); err != nil {
		return ""
	}
	if fm == nil {
		return ""
	}
	if desc, ok := fm["description"].(string); ok {
		return desc
	}
	return ""
}

// splitFrontmatter ports TomlIntegration._split_frontmatter (also identical to
// YamlIntegration._split_frontmatter): returns (frontmatter, body), or
// ("", content) when no complete frontmatter block is present.
func splitFrontmatter(content string) (string, string) {
	if !strings.HasPrefix(content, "---") {
		return "", content
	}
	lines := splitKeepends(content)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return "", content
	}
	frontmatterEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r\n") == "---" {
			frontmatterEnd = i
			break
		}
	}
	if frontmatterEnd == -1 {
		return "", content
	}
	frontmatter := strings.Join(lines[1:frontmatterEnd], "")
	body := strings.Join(lines[frontmatterEnd+1:], "")
	return frontmatter, body
}

// renderTomlString ports TomlIntegration._render_toml_string.
func renderTomlString(value string) string {
	if !strings.Contains(value, "\n") && !strings.Contains(value, "\r") {
		escaped := strings.ReplaceAll(value, "\\", "\\\\")
		escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
		return "\"" + escaped + "\""
	}

	escaped := strings.ReplaceAll(value, "\\", "\\\\")
	if !strings.Contains(escaped, "\"\"\"") {
		if strings.HasSuffix(escaped, "\"") {
			return "\"\"\"\n" + escaped + "\\\n\"\"\""
		}
		return "\"\"\"\n" + escaped + "\"\"\""
	}
	if !strings.Contains(value, "'''") && !strings.HasSuffix(value, "'") {
		return "'''\n" + value + "'''"
	}

	last := strings.ReplaceAll(value, "\\", "\\\\")
	last = strings.ReplaceAll(last, "\"", "\\\"")
	last = strings.ReplaceAll(last, "\n", "\\n")
	last = strings.ReplaceAll(last, "\r", "\\r")
	last = strings.ReplaceAll(last, "\t", "\\t")
	return "\"" + last + "\""
}

// renderToml ports TomlIntegration._render_toml.
func renderToml(description, body string) string {
	var lines []string
	if description != "" {
		lines = append(lines, "description = "+renderTomlString(description))
		lines = append(lines, "")
	}
	body = strings.TrimRight(body, "\n")
	lines = append(lines, "prompt = "+renderTomlString(body))
	return strings.Join(lines, "\n") + "\n"
}

// Setup ports TomlIntegration.setup.
func (ti *TomlIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := ti.CommandsDest(root)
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
	argPlaceholder := ti.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "{{args}}"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		description := tomlExtractDescription(string(raw))
		processed := ProcessTemplate(string(raw), ti.Info.Key, scriptType, argPlaceholder, ".")
		_, body := splitFrontmatter(processed)
		tomlContent := renderToml(description, body)
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(tomlContent, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}
	return created, nil
}
