// This file ports src/specify_cli/integrations/_helpers.py: internal utilities
// shared across the integration command modules (install / use / switch /
// upgrade / uninstall / status). The Python helpers wrap the lower-level state
// (integration_state.py → state.go) and runtime (integration_runtime.py →
// runtime.go) modules and add init-options.json bookkeeping, script-type
// resolution, --integration-options parsing, and default-integration
// persistence.
//
// Conventions vs. Python:
//
//   - _get_speckit_version() resolves lazily through _commands so tests can
//     monkeypatch it; Go has no equivalent indirection, so the version is read
//     directly from internal/version.Get().
//   - Python's console.print + typer.Exit(1) loud-fail UX is not reproduced
//     inside this package (kept console-free like the sibling state/status
//     files). Functions instead return errors; the CLI layer (init.go) is
//     responsible for rendering them and choosing the exit code. _read_
//     integration_json returns a *IntegrationJSONReadFatal whose Lines carry the
//     exact console markup lines for the caller to print verbatim.
//   - "str | None" is modelled as a plain string with "" meaning None where the
//     Python None path and the empty-string path are indistinguishable (e.g.
//     clean_integration_key), and as *string where they differ.
//   - The extension (un)registration helpers (_best_effort_extension_op,
//     _register_extensions_for_agent, _unregister_extensions_for_agent) are NOT
//     ported: internal/extensions has no Go implementation yet (no
//     ExtensionManager, no _print_cli_warning). They are deferred until that
//     package lands.
package intstate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/sharedinfra"
	"github.com/sorins/go-speckit/internal/version"
)

// getSpeckitVersion ports _get_speckit_version: the current Spec Kit version.
// The Python lazy-import indirection (for monkeypatching) has no Go analogue, so
// this reads internal/version.Get() directly.
func getSpeckitVersion() string { return version.Get() }

// ---------------------------------------------------------------------------
// JSON read / write helpers
// ---------------------------------------------------------------------------

// IntegrationJSONReadFatal ports the loud-fail branch of _read_integration_json:
// a fatal read error whose Lines are the exact console markup lines Python would
// print (in order) before raising typer.Exit(1). The CLI layer prints each line
// verbatim and exits with code 1.
type IntegrationJSONReadFatal struct {
	Lines []string
}

func (e *IntegrationJSONReadFatal) Error() string { return strings.Join(e.Lines, "\n") }

// ReadIntegrationJSON ports _read_integration_json: load
// .specify/integration.json, returning normalized state when present (an empty
// map when the file is absent). Each TryReadIntegrationJSON error variant is
// translated into the loud-fail UX: a *IntegrationJSONReadFatal carrying the
// console lines the caller must print before exiting 1.
func ReadIntegrationJSON(projectRoot string) (map[string]any, error) {
	path := filepath.Join(projectRoot, filepath.FromSlash(INTEGRATION_JSON))
	state, rerr := TryReadIntegrationJSON(projectRoot)
	if rerr == nil {
		if state == nil {
			return map[string]any{}, nil
		}
		return state, nil
	}

	var lines []string
	switch rerr.Kind {
	case "decode":
		lines = []string{
			fmt.Sprintf("[red]Error:[/red] %s contains invalid JSON or is not valid UTF-8.", path),
			fmt.Sprintf("Please fix or delete %s and retry.", INTEGRATION_JSON),
			fmt.Sprintf("[dim]Details:[/dim] %s", rerr.Detail),
		}
	case "os":
		lines = []string{
			fmt.Sprintf("[red]Error:[/red] Could not read %s.", path),
			fmt.Sprintf("Please fix file permissions or delete %s and retry.", INTEGRATION_JSON),
			fmt.Sprintf("[dim]Details:[/dim] %s", rerr.Detail),
		}
	case "not_object":
		lines = []string{
			fmt.Sprintf("[red]Error:[/red] %s must contain a JSON object, got %s.", path, rerr.Detail),
			fmt.Sprintf("Please fix or delete %s and retry.", INTEGRATION_JSON),
		}
	case "schema_too_new":
		schema := 0
		if rerr.Schema != nil {
			schema = *rerr.Schema
		}
		lines = []string{
			fmt.Sprintf(
				"[red]Error:[/red] %s uses integration state schema %d, but this CLI only supports schema %d.",
				path, schema, INTEGRATION_STATE_SCHEMA),
			"Please upgrade Spec Kit before modifying integrations.",
		}
	default:
		lines = []string{fmt.Sprintf("[red]Error:[/red] %s", rerr.Detail)}
	}
	return nil, &IntegrationJSONReadFatal{Lines: lines}
}

// SaveIntegrationJSON ports _write_integration_json: write
// .specify/integration.json with legacy-compatible state, resolving the Spec Kit
// version automatically. integrationKey "" means None; installed and settings
// may be nil.
func SaveIntegrationJSON(
	projectRoot string,
	integrationKey string,
	installed []string,
	settings map[string]map[string]any,
) error {
	var keyPtr *string
	if integrationKey != "" {
		keyPtr = &integrationKey
	}
	return WriteIntegrationJSON(projectRoot, getSpeckitVersion(), keyPtr, installed, settings)
}

// ---------------------------------------------------------------------------
// init-options.json helpers
// ---------------------------------------------------------------------------

// RefreshInitOptionsSpeckitVersion ports _refresh_init_options_speckit_version:
// refresh only the Spec Kit version recorded in init-options.json.
func RefreshInitOptionsSpeckitVersion(projectRoot string) error {
	opts := initoptions.LoadInitOptions(projectRoot)
	// Python: `if not isinstance(opts, dict) or not opts: return`.
	if len(opts) == 0 {
		return nil
	}
	opts["speckit_version"] = getSpeckitVersion()
	return initoptions.SaveInitOptions(projectRoot, opts)
}

// ClearInitOptionsForIntegration ports _clear_init_options_for_integration:
// clear active integration keys from init-options.json when they match.
func ClearInitOptionsForIntegration(projectRoot, integrationKey string) error {
	opts := initoptions.LoadInitOptions(projectRoot)
	if optString(opts, "integration") == integrationKey || optString(opts, "ai") == integrationKey {
		delete(opts, "integration")
		delete(opts, "ai")
		delete(opts, "ai_skills")
		return initoptions.SaveInitOptions(projectRoot, opts)
	}
	return nil
}

// RemoveIntegrationJSON ports _remove_integration_json: remove
// .specify/integration.json if it exists.
func RemoveIntegrationJSON(projectRoot string) error {
	path := filepath.Join(projectRoot, filepath.FromSlash(INTEGRATION_JSON))
	if _, err := os.Stat(path); err != nil {
		// Mirrors Path.exists(): a missing (or otherwise unstattable) file is a
		// no-op rather than an error.
		return nil
	}
	return os.Remove(path)
}

// UpdateInitOptionsForIntegration ports _update_init_options_for_integration:
// update init-options.json to reflect integration as the active one.
//
// scriptType "" means None (leaves the stored script untouched). parsedOptions
// reconstructs the skills-mode signal: Python reads the live
// isinstance(SkillsIntegration) / integration._skills_mode; Go cannot read the
// unexported copilot skills flag, so callers pass the parsed --integration-
// options and the check becomes Meta().Format == "SkillsIntegration" ||
// truthy(parsedOptions["skills"]). Only skills-format agents (Format ==
// "SkillsIntegration") and copilot (--skills) ever carry that signal, so the
// broadened check is behaviourally equivalent.
func UpdateInitOptionsForIntegration(
	projectRoot string,
	integration integrations.Integration,
	scriptType string,
	parsedOptions map[string]any,
) error {
	opts := initoptions.LoadInitOptions(projectRoot)
	opts["integration"] = integration.Key()
	opts["ai"] = integration.Key()
	opts["speckit_version"] = getSpeckitVersion()
	if scriptType != "" {
		opts["script"] = scriptType
	}
	if integration.Meta().Format == "SkillsIntegration" || pyTruthy(parsedOptions["skills"]) {
		opts["ai_skills"] = true
	} else {
		delete(opts, "ai_skills")
	}
	return initoptions.SaveInitOptions(projectRoot, opts)
}

// ---------------------------------------------------------------------------
// Script type resolution
// ---------------------------------------------------------------------------

// scriptTypeChoiceKeys is the set of valid script-type keys (SCRIPT_TYPE_CHOICES
// keys), sorted for the error message.
var scriptTypeChoiceKeys = func() (set map[string]struct{}, sorted []string) {
	set = map[string]struct{}{}
	for _, c := range agents.ScriptTypeChoices {
		set[c.Key] = struct{}{}
		sorted = append(sorted, c.Key)
	}
	sort.Strings(sorted)
	return set, sorted
}

// NormalizeScriptType ports _normalize_script_type: normalize and validate a
// script type from CLI/config sources. On failure it returns a plain error whose
// text mirrors the Python console message (the caller prepends "[red]Error:[/red]
// " and exits 1).
func NormalizeScriptType(scriptType, source string) (string, error) {
	set, sorted := scriptTypeChoiceKeys()
	normalized := strings.ToLower(strings.TrimSpace(scriptType))
	if _, ok := set[normalized]; ok {
		return normalized, nil
	}
	return "", fmt.Errorf(
		"Invalid script type %s from %s. Expected one of: %s.",
		pyReprStr(scriptType), source, strings.Join(sorted, ", "))
}

// ResolveScriptType ports _resolve_script_type: resolve the script type from the
// CLI flag (scriptType, "" == None) or init-options.json, defaulting to "ps" on
// Windows and "sh" elsewhere.
func ResolveScriptType(projectRoot, scriptType string) (string, error) {
	if scriptType != "" {
		return NormalizeScriptType(scriptType, "--script")
	}
	opts := initoptions.LoadInitOptions(projectRoot)
	if saved, ok := opts["script"].(string); ok && strings.TrimSpace(saved) != "" {
		return NormalizeScriptType(saved, ".specify/init-options.json")
	}
	if runtime.GOOS == "windows" {
		return "ps", nil
	}
	return "sh", nil
}

// ResolveIntegrationScriptType ports _resolve_integration_script_type: resolve
// the script type for an integration, preferring stored settings. scriptType ""
// means None.
func ResolveIntegrationScriptType(
	projectRoot string,
	state map[string]any,
	key string,
	scriptType string,
) (string, error) {
	if scriptType != "" {
		return NormalizeScriptType(scriptType, "--script")
	}
	if stored, ok := IntegrationSetting(state, key)["script"].(string); ok && strings.TrimSpace(stored) != "" {
		return NormalizeScriptType(stored, INTEGRATION_JSON+" integration_settings."+key+".script")
	}
	return ResolveScriptType(projectRoot, "")
}

// ---------------------------------------------------------------------------
// Integration options
// ---------------------------------------------------------------------------

// ParseIntegrationOptions ports _parse_integration_options: parse the
// --integration-options string into a dict matching the integration's declared
// options. Returns a nil map when no options are provided (Python "parsed or
// None"). Validation failures return a plain error whose text mirrors the Python
// console output (multiple console.print lines are folded with newlines); the
// caller prepends "[red]Error:[/red] " and exits 1.
func ParseIntegrationOptions(
	integration integrations.Integration,
	rawOptions string,
) (map[string]any, error) {
	tokens, err := shlexSplit(rawOptions)
	if err != nil {
		return nil, err
	}

	declaredOptions := integration.Options()
	declared := make(map[string]agents.IntegrationOption, len(declaredOptions))
	names := make([]string, 0, len(declaredOptions))
	for _, opt := range declaredOptions {
		declared[strings.TrimLeft(opt.Name, "-")] = opt
		names = append(names, opt.Name)
	}
	sort.Strings(names)
	allowed := strings.Join(names, ", ")

	parsed := map[string]any{}
	i := 0
	for i < len(tokens) {
		token := tokens[i]
		if !strings.HasPrefix(token, "-") {
			return nil, unknownOptionErr(
				fmt.Sprintf("Unexpected integration option value '%s'.", token), allowed)
		}
		name := strings.TrimLeft(token, "-")
		var value *string
		if idx := strings.Index(name, "="); idx >= 0 {
			v := name[idx+1:]
			name = name[:idx]
			value = &v
		}
		opt, ok := declared[name]
		if !ok {
			return nil, unknownOptionErr(
				fmt.Sprintf("Unknown integration option '%s'.", token), allowed)
		}
		key := strings.ReplaceAll(name, "-", "_")
		switch {
		case opt.IsFlag:
			if value != nil {
				return nil, fmt.Errorf(
					"Option '%s' is a flag and does not accept a value.", opt.Name)
			}
			parsed[key] = true
			i++
		case value != nil:
			parsed[key] = *value
			i++
		case i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1], "-"):
			parsed[key] = tokens[i+1]
			i += 2
		default:
			return nil, fmt.Errorf("Option '%s' requires a value.", opt.Name)
		}
	}
	if len(parsed) == 0 {
		return nil, nil
	}
	return parsed, nil
}

// unknownOptionErr folds Python's two console.print lines (the error line plus
// the optional "Allowed options:" line) into one plain error message.
func unknownOptionErr(message, allowed string) error {
	if allowed != "" {
		return errors.New(message + "\nAllowed options: " + allowed)
	}
	return errors.New(message)
}

// ResolveIntegrationOptionsDefault ports _resolve_integration_options: resolve
// raw and parsed options for an integration operation using
// ParseIntegrationOptions as the parser. rawOptions is nil == None; returns
// (raw, parsed, err) where raw/parsed may be nil == None.
//
// When rawOptions is non-nil it carries unvalidated user input, so a parse
// failure is surfaced as an error (Python parses it via _parse_integration_
// options, which can typer.Exit(1)). On the stored-options path (rawOptions ==
// nil) the raw was already validated when it was written, so a re-parse failure
// there degrades to a nil parsed map, matching that invariant.
func ResolveIntegrationOptionsDefault(
	integration integrations.Integration,
	state map[string]any,
	key string,
	rawOptions *string,
) (*string, map[string]any, error) {
	if rawOptions != nil {
		parsed, err := ParseIntegrationOptions(integration, *rawOptions)
		if err != nil {
			return nil, nil, err
		}
		return rawOptions, parsed, nil
	}
	parse := func(integ integrations.Integration, raw string) map[string]any {
		parsed, _ := ParseIntegrationOptions(integ, raw)
		return parsed
	}
	raw, parsed := ResolveIntegrationOptions(integration, state, key, nil, parse)
	return raw, parsed, nil
}

// ---------------------------------------------------------------------------
// Default integration persistence
// ---------------------------------------------------------------------------

// SharedTemplateRefreshError ports _SharedTemplateRefreshError: raised when
// default integration metadata should not be persisted because the shared
// infrastructure refresh failed. The CLI layer renders it as
// "[red]Error:[/red] {msg}" and exits 1.
type SharedTemplateRefreshError struct {
	Key string
	Err error
}

func (e *SharedTemplateRefreshError) Error() string {
	return fmt.Sprintf("Failed to refresh shared infrastructure for '%s': %v", e.Key, e.Err)
}

func (e *SharedTemplateRefreshError) Unwrap() error { return e.Err }

// SetDefaultOptions carries the keyword arguments of _set_default_integration.
// Note: Python defaults RefreshTemplates to True; the Go zero value is false, so
// callers must set RefreshTemplates explicitly to request the template refresh.
type SetDefaultOptions struct {
	ScriptType            string         // "" == None
	RawOptions            *string        // nil == None
	ParsedOptions         map[string]any // nil == None
	RefreshTemplates      bool           // Python default: True
	RefreshTemplatesForce bool
	RefreshHint           string // "" == None
}

// SetDefaultIntegration ports _set_default_integration: persist key as the
// default integration and align active runtime metadata (shared infra refresh,
// integration.json, init-options.json). On refresh failure it returns a
// *SharedTemplateRefreshError.
func SetDefaultIntegration(
	projectRoot string,
	state map[string]any,
	key string,
	integration integrations.Integration,
	installedKeys []string,
	opts SetDefaultOptions,
) error {
	resolvedScript, err := ResolveIntegrationScriptType(projectRoot, state, key, opts.ScriptType)
	if err != nil {
		return err
	}
	settings := WithIntegrationSetting(
		state, key, integration, &resolvedScript, opts.RawOptions, opts.ParsedOptions)

	if opts.RefreshTemplates {
		separator := InvokeSeparatorForIntegration(
			integration,
			map[string]any{"integration_settings": settings},
			key,
			opts.ParsedOptions,
		)
		if _, ierr := sharedinfra.InstallSharedInfra(projectRoot, resolvedScript, sharedinfra.InstallOptions{
			Version:         getSpeckitVersion(),
			Force:           opts.RefreshTemplatesForce,
			InvokeSeparator: separator,
			RefreshManaged:  true,
			RefreshHint:     opts.RefreshHint,
		}); ierr != nil {
			return &SharedTemplateRefreshError{Key: key, Err: ierr}
		}
	}

	if err := SaveIntegrationJSON(projectRoot, key, installedKeys, settings); err != nil {
		return err
	}
	return UpdateInitOptionsForIntegration(projectRoot, integration, resolvedScript, opts.ParsedOptions)
}

// ---------------------------------------------------------------------------
// CLI formatting helpers
// ---------------------------------------------------------------------------

// CLIErrorDetail ports _cli_error_detail: a compact one-line exception detail
// for CLI output. When the message is empty it falls back to the error's Go type
// name (Python uses the exception class name).
func CLIErrorDetail(err error) string {
	if err == nil {
		return "<nil>"
	}
	detail := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if detail != "" {
		return detail
	}
	name := fmt.Sprintf("%T", err)
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		name = name[idx+1:]
	}
	return name
}

// CLIPhaseLabel ports _cli_phase_label: a stable operation label for
// user-visible diagnostics. target "" means None.
func CLIPhaseLabel(phase, targetKind, target string) string {
	label := strings.TrimSpace(phase + " " + targetKind)
	if target != "" {
		label = label + " '" + target + "'"
	}
	return label
}

// ---------------------------------------------------------------------------
// small helpers
// ---------------------------------------------------------------------------

// optString returns opts[key] when it is a string, else "".
func optString(opts map[string]any, key string) string {
	if s, ok := opts[key].(string); ok {
		return s
	}
	return ""
}

// pyReprStr mimics Python's repr() of a str for use in the {value!r} error
// messages: single quotes unless the value contains a single quote and no double
// quote (then double quotes), with backslash / the quote char / \n \r \t and
// other control characters escaped. Printable non-control characters (including
// non-ASCII) are kept verbatim.
func pyReprStr(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// shlexSplit ports Python's shlex.split(s) in POSIX mode with
// whitespace_split=True and no comment characters, matching the tokenizer used
// by _parse_integration_options. It is copied from the unexported shlexSplit in
// internal/integrations (which cannot be imported) to avoid editing that
// package. Returns an error mirroring the ValueError CPython raises for an
// unterminated quote ("No closing quotation") or a dangling escape ("No escaped
// character").
func shlexSplit(s string) ([]string, error) {
	const (
		whitespace    = " \t\r\n"
		quotes        = "'\""
		escape        = "\\"
		escapedquotes = "\""
	)

	runes := []rune(s)
	i := 0
	n := len(runes)

	read := func() (rune, bool) {
		if i >= n {
			return 0, false
		}
		r := runes[i]
		i++
		return r, true
	}

	var tokens []string

	for {
		var token strings.Builder
		haveToken := false
		quoted := false
		state := " "
		escapedstate := " "
		ended := false

		for {
			nextchar, ok := read()

			switch {
			case state == " ":
				if !ok {
					ended = true
					goto emit
				} else if strings.ContainsRune(whitespace, nextchar) {
					if haveToken || quoted {
						goto emit
					}
					continue
				} else if strings.ContainsRune(escape, nextchar) {
					escapedstate = "a"
					state = string(nextchar)
				} else if strings.ContainsRune(quotes, nextchar) {
					state = string(nextchar)
				} else {
					token.WriteRune(nextchar)
					haveToken = true
					state = "a"
				}

			case strings.ContainsRune(quotes, []rune(state)[0]) && state != " " && state != "a":
				quoted = true
				if !ok {
					return nil, errors.New("No closing quotation")
				}
				if string(nextchar) == state {
					state = "a"
				} else if strings.ContainsRune(escape, nextchar) &&
					strings.ContainsRune(escapedquotes, []rune(state)[0]) {
					escapedstate = state
					state = string(nextchar)
				} else {
					token.WriteRune(nextchar)
					haveToken = true
				}

			case strings.ContainsRune(escape, []rune(state)[0]):
				if !ok {
					return nil, errors.New("No escaped character")
				}
				if strings.ContainsRune(quotes, []rune(escapedstate)[0]) &&
					escapedstate != " " && escapedstate != "a" &&
					string(nextchar) != state && string(nextchar) != escapedstate {
					token.WriteString(state)
				}
				token.WriteRune(nextchar)
				haveToken = true
				state = escapedstate

			case state == "a":
				if !ok {
					ended = true
					goto emit
				} else if strings.ContainsRune(whitespace, nextchar) {
					state = " "
					if haveToken || quoted {
						goto emit
					}
					continue
				} else if strings.ContainsRune(quotes, nextchar) {
					state = string(nextchar)
				} else if strings.ContainsRune(escape, nextchar) {
					escapedstate = "a"
					state = string(nextchar)
				} else {
					token.WriteRune(nextchar)
					haveToken = true
				}
			}
		}

	emit:
		result := token.String()
		if ended && !quoted && result == "" {
			break
		}
		tokens = append(tokens, result)
	}

	return tokens, nil
}
