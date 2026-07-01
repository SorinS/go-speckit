// Package intcommands ports the `specify integration ...` Typer command group to
// cobra. It is a faithful 1:1 port of the handlers in
// src/specify_cli/integrations/_commands.py (registration),
// _install_commands.py (install / uninstall), _query_commands.py (list / status
// / use / search / info + catalog list/add/remove), _migrate_commands.py (switch
// / upgrade), and _scaffold_commands.py (scaffold).
//
// This file collects the shared glue that the Python handlers reach for through
// the top-level package (`_require_specify_project`, `_install_shared_infra`,
// `_install_shared_infra_or_exit`, `ensure_executable_scripts`,
// `_print_cli_warning`, `_set_default_integration_or_exit`) plus the rich-markup
// helpers. Those top-level helpers are NOT exported from internal/cli (they are
// lowercase there), so they are reimplemented here mirroring the workflows
// command-group precedent (internal/workflows/commands.go).
//
// Deviations from Python:
//
//   - Extension (un)registration (_register_extensions_for_agent /
//     _unregister_extensions_for_agent) is a no-op: internal/extensions is not
//     ported. The Python helpers are best-effort (they swallow every exception
//     and print only on failure), so a no-op is byte-identical to the common
//     "no enabled extensions" case; a warning would only ever appear on failure.
package intcommands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/integrations"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/sorins/go-speckit/internal/sharedinfra"
	"github.com/sorins/go-speckit/internal/util"
	"github.com/sorins/go-speckit/internal/version"
)

// ---------------------------------------------------------------------------
// Exit-code plumbing (mirrors typer.Exit; see internal/workflows/commands.go
// and cmd/specify/main.go which dispatches on the Code() int interface).
// ---------------------------------------------------------------------------

type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCode) Code() int     { return e.code }

// exit returns a non-nil exit error for code, mirroring `raise typer.Exit(code)`.
func exit(code int) error { return exitCode{code: code} }

// ---------------------------------------------------------------------------
// Console helpers
// ---------------------------------------------------------------------------

// printErr prints an error line with the red prefix, mirroring
// console.print(f"[red]Error:[/red] {msg}").
func printErr(msg string) { console.Print("[red]Error:[/red] " + msg) }

// renderCLIError renders a plain (possibly multi-line) error whose first line
// takes the "[red]Error:[/red] " prefix and whose remaining lines print as-is.
// This matches the Python helpers that fold several console.print calls into one
// error value (e.g. _parse_integration_options' "Error" + "Allowed options"
// pair; NormalizeScriptType is single-line).
func renderCLIError(err error) {
	lines := strings.Split(err.Error(), "\n")
	printErr(lines[0])
	for _, l := range lines[1:] {
		console.Print(l)
	}
}

// printCLIWarning ports specify_cli._print_cli_warning.
func printCLIWarning(phase, targetKind, target string, err error, continuing string) {
	label := intstate.CLIPhaseLabel(phase, targetKind, target)
	console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] Failed to %s: %s", label, intstate.CLIErrorDetail(err)))
	if continuing != "" {
		console.Print("[dim]" + continuing + "[/dim]")
	}
}

// ---------------------------------------------------------------------------
// Project resolution
// ---------------------------------------------------------------------------

// requireSpecifyProject ports specify_cli._require_specify_project: return the
// current working directory when it is a spec-kit project (has a .specify/
// directory), else print the error and exit(1).
func requireSpecifyProject() (string, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		projectRoot = "."
	}
	if !isDir(filepath.Join(projectRoot, ".specify")) {
		printErr("Not a spec-kit project (no .specify/ directory)")
		console.Print("Run this command from a spec-kit project root")
		return "", exit(1)
	}
	return projectRoot, nil
}

// readIntegrationJSONOrExit ports _read_integration_json: load
// .specify/integration.json, or print the fatal read lines verbatim and exit(1).
func readIntegrationJSONOrExit(projectRoot string) (map[string]any, error) {
	state, err := intstate.ReadIntegrationJSON(projectRoot)
	if err != nil {
		var fatal *intstate.IntegrationJSONReadFatal
		if errors.As(err, &fatal) {
			for _, l := range fatal.Lines {
				console.Print(l)
			}
			return nil, exit(1)
		}
		return nil, err
	}
	return state, nil
}

// ---------------------------------------------------------------------------
// Shared infrastructure
// ---------------------------------------------------------------------------

// installSharedInfra ports specify_cli._install_shared_infra.
func installSharedInfra(projectPath, scriptType string, force bool, invokeSeparator string, refreshManaged bool, refreshHint string) error {
	_, err := sharedinfra.InstallSharedInfra(projectPath, scriptType, sharedinfra.InstallOptions{
		Version:         version.Get(),
		Force:           force,
		InvokeSeparator: invokeSeparator,
		RefreshManaged:  refreshManaged,
		RefreshHint:     refreshHint,
	})
	return err
}

// installSharedInfraOrExit ports specify_cli._install_shared_infra_or_exit: on a
// (ValueError, OSError) failure print the error and exit(1).
func installSharedInfraOrExit(projectPath, scriptType string, force bool, invokeSeparator string, refreshManaged bool, refreshHint string) error {
	if err := installSharedInfra(projectPath, scriptType, force, invokeSeparator, refreshManaged, refreshHint); err != nil {
		printErr("Failed to install shared infrastructure: " + err.Error())
		return exit(1)
	}
	return nil
}

// ensureExecutableScripts ports specify_cli.ensure_executable_scripts (the
// no-tracker branch used by the integration commands): add execute bits to POSIX
// .sh scripts (with a "#!" shebang) under .specify/scripts and
// .specify/extensions. No-op on Windows.
func ensureExecutableScripts(projectPath string) {
	if runtime.GOOS == "windows" {
		return
	}
	scanRoots := []string{
		filepath.Join(projectPath, ".specify", "scripts"),
		filepath.Join(projectPath, ".specify", "extensions"),
	}
	var failures []string
	updated := 0
	for _, root := range scanRoots {
		if !isDir(root) {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() || !strings.HasSuffix(path, ".sh") {
				return nil
			}
			if err := chmodScript(path); err != nil {
				if err != errSkipScript {
					failures = append(failures, fmt.Sprintf("%s: %s", util.DisplayProjectPath(projectPath, path), err.Error()))
				}
				return nil
			}
			updated++
			return nil
		})
	}
	if updated > 0 {
		console.Print(fmt.Sprintf("[cyan]Updated execute permissions on %d script(s) recursively[/cyan]", updated))
	}
	if len(failures) > 0 {
		console.Print("[yellow]Some scripts could not be updated:[/yellow]")
		for _, f := range failures {
			console.Print("  - " + f)
		}
	}
}

// errSkipScript signals a script that ensure_executable_scripts silently skips.
var errSkipScript = errors.New("skip")

// chmodScript adds the execute bits to a single POSIX shell script, mirroring
// the per-file logic in ensure_executable_scripts.
func chmodScript(path string) error {
	li, err := os.Lstat(path)
	if err != nil {
		return errSkipScript
	}
	if li.Mode()&os.ModeSymlink != 0 || !li.Mode().IsRegular() {
		return errSkipScript
	}
	f, err := os.Open(path)
	if err != nil {
		return errSkipScript
	}
	var head [2]byte
	n, _ := f.Read(head[:])
	f.Close()
	if n < 2 || string(head[:2]) != "#!" {
		return errSkipScript
	}
	st, err := os.Stat(path)
	if err != nil {
		return errSkipScript
	}
	mode := st.Mode().Perm()
	if mode&0o111 != 0 {
		return errSkipScript
	}
	newMode := mode
	if mode&0o400 != 0 {
		newMode |= 0o100
	}
	if mode&0o040 != 0 {
		newMode |= 0o010
	}
	if mode&0o004 != 0 {
		newMode |= 0o001
	}
	if newMode&0o100 == 0 {
		newMode |= 0o100
	}
	return os.Chmod(path, newMode)
}

// ---------------------------------------------------------------------------
// Default-integration persistence
// ---------------------------------------------------------------------------

// setDefaultIntegrationOrExit ports _set_default_integration_or_exit: run
// _set_default_integration and, on a _SharedTemplateRefreshError, print the
// error and exit(1). Any other error propagates (Python catches only that type).
func setDefaultIntegrationOrExit(
	projectRoot string,
	state map[string]any,
	key string,
	integration integrations.Integration,
	installedKeys []string,
	opts intstate.SetDefaultOptions,
) error {
	err := intstate.SetDefaultIntegration(projectRoot, state, key, integration, installedKeys, opts)
	if err == nil {
		return nil
	}
	var ste *intstate.SharedTemplateRefreshError
	if errors.As(err, &ste) {
		printErr(err.Error())
		return exit(1)
	}
	return err
}

// ---------------------------------------------------------------------------
// Extension registration (deferred — see package doc)
// ---------------------------------------------------------------------------

// registerExtensionsForAgent ports _register_extensions_for_agent as a no-op
// (internal/extensions is not ported; the Python helper is best-effort and
// silent on success).
func registerExtensionsForAgent(projectRoot, agentKey, continuing string) {}

// unregisterExtensionsForAgent ports _unregister_extensions_for_agent as a
// no-op, for the same reason.
func unregisterExtensionsForAgent(projectRoot, agentKey, continuing string) {}

// ---------------------------------------------------------------------------
// Option/name/state helpers
// ---------------------------------------------------------------------------

// getIntegration ports integrations.get_integration.
func getIntegration(key string) integrations.Integration { return integrations.For(key) }

// integrationName ports (integration.config or {}).get("name", key).
func integrationName(integ integrations.Integration, key string) string {
	if integ != nil {
		if n := integ.Meta().Config.Name; n != "" {
			return n
		}
	}
	return key
}

// resolveIntegrationOptions ports _resolve_integration_options. When rawOptions
// is non-nil a parse failure surfaces as an error (the caller renders it and
// exits 1); on the stored path (rawOptions == nil) it never errors.
func resolveIntegrationOptions(
	integ integrations.Integration,
	state map[string]any,
	key string,
	rawOptions *string,
) (*string, map[string]any, error) {
	return intstate.ResolveIntegrationOptionsDefault(integ, state, key, rawOptions)
}

// dedupeAppend ports _dedupe_integration_keys([*installed_keys, key]).
func dedupeAppend(installedKeys []string, key string) []string {
	items := make([]any, 0, len(installedKeys)+1)
	for _, k := range installedKeys {
		items = append(items, k)
	}
	items = append(items, key)
	return intstate.DedupeIntegrationKeys(items)
}

// derefOr returns *p or "" when p is nil.
func derefOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// containsStr reports whether xs contains s.
func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// isDir reports whether path is a directory.
func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// pathExistsFollow ports Path.exists() (follows symlinks).
func pathExistsFollow(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
