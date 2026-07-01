// This file ports integrations/forge/__init__.py — the Forge (forgecode.dev)
// integration. Forge extends MarkdownIntegration but applies several unique
// transformations: it uses {{parameters}} instead of $ARGUMENTS, strips the
// `handoffs` frontmatter key (which causes Forge to hang), and injects a
// hyphenated `name` frontmatter value when missing.
package integrations

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// ForgeIntegration ports integrations.forge.ForgeIntegration.
type ForgeIntegration struct {
	MarkdownIntegration
}

// forgeFormatCommandName ports format_forge_command_name: convert a command
// name to Forge-compatible hyphenated format (idempotent).
func forgeFormatCommandName(cmdName string) string {
	// Already in hyphenated format - return as-is (idempotent).
	if strings.HasPrefix(cmdName, "speckit-") {
		return cmdName
	}

	// Strip 'speckit.' prefix if present.
	shortName := cmdName
	if strings.HasPrefix(shortName, "speckit.") {
		shortName = shortName[len("speckit."):]
	}

	// Replace all dots with hyphens.
	shortName = strings.ReplaceAll(shortName, ".", "-")

	// Return with 'speckit-' prefix.
	return "speckit-" + shortName
}

// Setup ports ForgeIntegration.setup: run the standard Markdown template
// pipeline, then apply Forge-specific transformations.
func (fi *ForgeIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := fi.CommandsDest(root)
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
	argPlaceholder := fi.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "{{parameters}}"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		// Process template with standard MarkdownIntegration logic.
		processed := ProcessTemplate(string(raw), fi.Info.Key, scriptType, argPlaceholder, fi.Info.InvokeSeparator)

		// FORGE-SPECIFIC: Ensure any remaining $ARGUMENTS placeholders are
		// converted to {{parameters}}.
		processed = strings.ReplaceAll(processed, "$ARGUMENTS", argPlaceholder)

		// FORGE-SPECIFIC: Apply frontmatter transformations.
		processed = fi.applyForgeTransformations(processed, stemOf(name))

		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(processed, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}
	return created, nil
}

// applyForgeTransformations ports ForgeIntegration._apply_forge_transformations:
//  1. Strip the 'handoffs' frontmatter key (incompatible with Forge).
//  2. Inject a 'name' field when missing (using the hyphenated formatter).
func (fi *ForgeIntegration) applyForgeTransformations(content, templateName string) string {
	// Parse frontmatter.
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return content
	}

	// Find end of frontmatter.
	frontmatterEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			frontmatterEnd = i
			break
		}
	}

	if frontmatterEnd == -1 {
		return content
	}

	frontmatterLines := lines[1:frontmatterEnd]
	bodyLines := lines[frontmatterEnd+1:]

	// 1. Strip 'handoffs' key.
	var filteredFrontmatter []string
	skipUntilOutdent := false
	for _, line := range frontmatterLines {
		if skipUntilOutdent {
			// Skip indented lines under handoffs:.
			if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
				continue
			}
			skipUntilOutdent = false
		}

		if strings.HasPrefix(strings.TrimSpace(line), "handoffs:") {
			skipUntilOutdent = true
			continue
		}

		filteredFrontmatter = append(filteredFrontmatter, line)
	}

	// 2. Inject 'name' field if missing (using centralized formatter).
	hasName := false
	for _, line := range filteredFrontmatter {
		if strings.HasPrefix(strings.TrimSpace(line), "name:") {
			hasName = true
			break
		}
	}
	if !hasName {
		cmdName := forgeFormatCommandName(templateName)
		filteredFrontmatter = append([]string{"name: " + cmdName}, filteredFrontmatter...)
	}

	// Reconstruct content.
	result := append([]string{"---"}, filteredFrontmatter...)
	result = append(result, "---")
	result = append(result, bodyLines...)
	return strings.Join(result, "\n")
}

func init() {
	RegisterOverride("forge", func(m *agents.IntegrationMeta) Integration {
		return &ForgeIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
