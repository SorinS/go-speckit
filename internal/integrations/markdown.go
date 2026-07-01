// This file ports base.MarkdownIntegration — the concrete base for standard
// Markdown-format integrations (the common case, ~20 agents).
package integrations

import (
	"os"
	"path/filepath"

	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// MarkdownIntegration ports base.MarkdownIntegration.
type MarkdownIntegration struct {
	Base
}

// BuildExecArgs ports MarkdownIntegration.build_exec_args.
func (mi *MarkdownIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	if !mi.Info.Config.RequiresCLI {
		return nil
	}
	args := []string{mi.resolveExecutable(), "-p", prompt}
	args = mi.applyExtraArgsEnvVar(args)
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--output-format", "json")
	}
	return args
}

// Setup ports MarkdownIntegration.setup: process each command template through
// the placeholder pipeline and write it as-is (Markdown).
func (mi *MarkdownIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := mi.CommandsDest(root)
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
	argPlaceholder := mi.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "$ARGUMENTS"
	}

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		processed := ProcessTemplate(string(raw), mi.Info.Key, scriptType, argPlaceholder, ".")
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(processed, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}
	return created, nil
}
