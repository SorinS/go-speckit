// This file ports the Cline IDE integration
// (src/specify_cli/integrations/cline/__init__.py). It embeds the Markdown
// format base and customises three things: hyphenated command filenames
// (speckit-git-commit.md), a hyphen invoke separator when processing templates,
// and a post-processing pass that injects a dot-to-hyphen hook note and
// rewrites dotted handoff agent references to hyphenated slash-command names.
package integrations

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// clineInvokeSeparator ports ClineIntegration.invoke_separator: Cline renders
// slash commands with hyphens (e.g. /speckit-plan), so shared templates are
// processed with "-" instead of the default ".".
const clineInvokeSeparator = "-"

// clineFormatCommandName ports format_cline_command_name: convert a command
// name to Cline's hyphenated form. The function is idempotent — already
// hyphenated names are returned unchanged.
//
//	"plan"                → "speckit-plan"
//	"speckit.plan"        → "speckit-plan"
//	"speckit.git.commit"  → "speckit-git-commit"
func clineFormatCommandName(cmdName string) string {
	cmdName = strings.ReplaceAll(cmdName, ".", "-")
	if !strings.HasPrefix(cmdName, "speckit-") {
		cmdName = "speckit-" + cmdName
	}
	return cmdName
}

// clineHookNoteRe ports the regex in ClineIntegration._inject_hook_command_note.
var clineHookNoteRe = regexp.MustCompile(`(?m)^(\s*)(- For each executable hook, output the following[^\r\n]*)(\r\n|\n|$)`)

// clineHandoffRe ports the regex in ClineIntegration._rewrite_handoff_references.
var clineHandoffRe = regexp.MustCompile(`(?m)^(\s*agent:\s*)(speckit\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*)`)

// ClineIntegration ports ClineIntegration (Cline IDE).
type ClineIntegration struct {
	MarkdownIntegration
}

// CommandFilename ports ClineIntegration.command_filename: Cline uses
// hyphenated filenames (e.g. speckit-git-commit.md).
func (ci *ClineIntegration) CommandFilename(stem string) string {
	return clineFormatCommandName(stem) + ".md"
}

// clineInjectHookCommandNote ports ClineIntegration._inject_hook_command_note:
// insert a dot-to-hyphen note before each hook output instruction, matching the
// instruction's indentation. Skips entirely if the note is already present.
func clineInjectHookCommandNote(content string) string {
	if strings.Contains(content, "replace dots") {
		return content
	}
	note := strings.TrimSuffix(hookCommandNote, "\n")
	return clineHookNoteRe.ReplaceAllStringFunc(content, func(match string) string {
		sub := clineHookNoteRe.FindStringSubmatch(match)
		indent := sub[1]
		instruction := sub[2]
		eol := sub[3]
		return indent + note + eol + indent + instruction + eol
	})
}

// clineRewriteHandoffReferences ports
// ClineIntegration._rewrite_handoff_references: replace dot-notation agent
// references in handoffs with hyphens.
func clineRewriteHandoffReferences(content string) string {
	return clineHandoffRe.ReplaceAllStringFunc(content, func(match string) string {
		sub := clineHandoffRe.FindStringSubmatch(match)
		return sub[1] + clineFormatCommandName(sub[2])
	})
}

// clinePostProcessContent ports ClineIntegration.post_process_content: apply
// Cline-specific transformations to command content.
func clinePostProcessContent(content string) string {
	updated := clineInjectHookCommandNote(content)
	updated = clineRewriteHandoffReferences(updated)
	return updated
}

// Setup ports ClineIntegration.setup: run the Markdown setup pipeline with the
// hyphen invoke separator, then post-process each generated .md command file.
func (ci *ClineIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	// super().setup() — MarkdownIntegration.setup, but process_template is
	// overridden to default invoke_separator to "-".
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := ci.CommandsDest(root)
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
	argPlaceholder := ci.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "$ARGUMENTS"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		processed := ProcessTemplate(string(raw), ci.Info.Key, scriptType, argPlaceholder, clineInvokeSeparator)
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(processed, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}

	// Post-process generated command files.
	for _, path := range created {
		// Only touch .md files under the commands directory.
		rel, relErr := filepath.Rel(destResolved, path)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if filepath.Ext(path) != ".md" {
			continue
		}

		contentBytes, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		content := string(contentBytes)

		updated := clinePostProcessContent(content)

		if updated != content {
			if err := os.WriteFile(path, []byte(updated), 0o666); err != nil {
				return nil, err
			}
			relRoot, err := filepath.Rel(root, path)
			if err != nil {
				return nil, err
			}
			if err := m.RecordExisting(filepath.ToSlash(relRoot), false); err != nil {
				return nil, err
			}
		}
	}

	return created, nil
}

func init() {
	RegisterOverride("cline", func(m *agents.IntegrationMeta) Integration {
		return &ClineIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
