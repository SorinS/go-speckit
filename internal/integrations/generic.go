// This file ports src/specify_cli/integrations/generic/__init__.py — the
// "bring your own agent" integration. It is stateless: the output directory is
// supplied at call time via the required --commands-dir option (parsed into
// opts.Parsed["commands_dir"], or recovered from a raw_options string) rather
// than from static config, so it has no fixed folder and cannot use the shared
// CommandsDest helper.
package integrations

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// GenericIntegration ports generic.GenericIntegration: a Markdown-format
// integration for user-specified agents whose commands directory is provided
// dynamically via --commands-dir.
type GenericIntegration struct {
	MarkdownIntegration
}

// genericResolveCommandsDir ports GenericIntegration._resolve_commands_dir:
// extract --commands-dir from parsed options or, failing that, from a
// raw_options string. Returns the directory or an error.
//
// SetupOpts has no dedicated raw_options field, so the raw-options fallback is
// keyed off opts.Parsed["raw_options"] when present; for the generic
// integration the only declared option is --commands-dir → commands_dir, so
// "raw_options" can never collide with a real parsed key.
func genericResolveCommandsDir(parsed map[string]any) (string, error) {
	if parsed != nil {
		if commandsDir, ok := parsed["commands_dir"].(string); ok && commandsDir != "" {
			return commandsDir, nil
		}

		// Fall back to raw_options (--integration-options="--commands-dir ...").
		if raw, ok := parsed["raw_options"].(string); ok && raw != "" {
			tokens, err := shlexSplit(raw)
			if err != nil {
				return "", err
			}
			for i, token := range tokens {
				if token == "--commands-dir" && i+1 < len(tokens) {
					return tokens[i+1], nil
				}
				if strings.HasPrefix(token, "--commands-dir=") {
					return strings.SplitN(token, "=", 2)[1], nil
				}
			}
		}
	}

	return "", fmt.Errorf(
		"--commands-dir is required for the generic integration")
}

// CommandsDest ports GenericIntegration.commands_dest: unsupported — the output
// directory is resolved from parsed options in Setup, not from instance state.
// It shadows the promoted Base.CommandsDest so any direct call raises.
func (gi *GenericIntegration) CommandsDest(root string) (string, error) {
	return "", fmt.Errorf(
		"GenericIntegration.commands_dest() cannot be called directly; " +
			"the output directory is resolved from parsed_options in setup()")
}

// Setup ports GenericIntegration.setup: install command templates to the
// user-provided commands directory. The directory is resolved first (so a
// missing --commands-dir raises even when there are no templates), then the
// standard Markdown pipeline runs against it.
func (gi *GenericIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	commandsDir, err := genericResolveCommandsDir(opts.Parsed)
	if err != nil {
		return nil, err
	}

	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	// Python: dest = (project_root / commands_dir).resolve(). pathlib's "/"
	// discards the left operand when the right is absolute, so an absolute
	// --commands-dir must NOT be joined onto root (otherwise the escape check
	// below would wrongly pass).
	dest := commandsDir
	if !filepath.IsAbs(commandsDir) {
		dest = filepath.Join(root, commandsDir)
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
	argPlaceholder := "$ARGUMENTS"

	var created []string
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		processed := ProcessTemplate(string(raw), gi.Info.Key, scriptType, argPlaceholder, ".")
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(processed, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}

	return created, nil
}

func init() {
	RegisterOverride("generic", func(m *agents.IntegrationMeta) Integration {
		return &GenericIntegration{MarkdownIntegration{Base{Info: m}}}
	})
}
