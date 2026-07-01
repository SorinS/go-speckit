// Package integrations ports src/specify_cli/integrations/base.py — the
// contract every AI-assistant integration implements, plus the four concrete
// format bases (Markdown, TOML, YAML, Skills).
//
// Go has no class inheritance or virtual dispatch, so the Python design is
// mapped as follows:
//
//   - Python IntegrationBase (abstract)      → Go interface Integration + struct Base.
//   - Python MarkdownIntegration/…           → Go structs embedding Base, each
//     overriding the methods their Python counterpart overrides.
//   - Python's implicit “self“ virtual     → the shared format setup() methods take an
//     dispatch (setup calls self.command_       explicit “self Integration“ argument so
//     filename / self.post_process_…)           they can dispatch to per-integration overrides.
//
// The four concrete bases live in markdown.go, toml.go, yaml.go and skills.go;
// the PyYAML-compatible header emitter lives in pyyaml.go; the POSIX shlex
// splitter in shlex.go; the NewFromMeta factory in factory.go.
package integrations

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"github.com/sorins/go-speckit/internal/registrar"
)

// hookCommandNote ports base._HOOK_COMMAND_NOTE.
const hookCommandNote = "- When constructing slash commands from hook command names, " +
	"replace dots (`.`) with hyphens (`-`). " +
	"For example, `speckit.git.commit` → `/speckit-git-commit`.\n"

// coreCommandTemplateOrder ports base._CORE_COMMAND_TEMPLATE_ORDER.
var coreCommandTemplateOrder = []string{
	"analyze",
	"clarify",
	"constitution",
	"implement",
	"converge",
	"plan",
	"checklist",
	"specify",
	"tasks",
	"taskstoissues",
}

// coreCommandTemplateRank ports base._CORE_COMMAND_TEMPLATE_RANK.
var coreCommandTemplateRank = func() map[string]int {
	m := make(map[string]int, len(coreCommandTemplateOrder))
	for i, c := range coreCommandTemplateOrder {
		m[c] = i
	}
	return m
}()

// SetupOpts carries the keyword options Python's setup(**opts) accepts.
// ScriptType ports opts["script_type"] (default "sh"); Parsed ports
// parsed_options.
type SetupOpts struct {
	ScriptType string
	Parsed     map[string]any
}

// DispatchOpts carries the keyword-only arguments of dispatch_command.
type DispatchOpts struct {
	ProjectRoot string // "" → None
	Model       string // "" → None
	Timeout     int    // seconds; 0 → default 600
	Stream      bool
}

// DispatchResult ports the dict returned by dispatch_command.
type DispatchResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Integration is the Go equivalent of Python's IntegrationBase contract.
//
// Setup takes an explicit “self“ so the shared, per-format setup logic can
// dispatch back to per-integration overrides of CommandFilename,
// PostProcessSkillContent and EffectiveInvokeSeparator (Go embedding does not
// provide virtual dispatch on its own).
type Integration interface {
	// Meta returns the static registry metadata (Python class attrs config /
	// registrar_config / invoke_separator …).
	Meta() *agents.IntegrationMeta
	// Key ports IntegrationBase.key.
	Key() string
	// Options ports IntegrationBase.options().
	Options() []agents.IntegrationOption
	// EffectiveInvokeSeparator ports effective_invoke_separator.
	EffectiveInvokeSeparator(parsed map[string]any) string
	// CommandFilename ports command_filename.
	CommandFilename(stem string) string
	// BuildExecArgs ports build_exec_args; returns nil when the integration
	// does not support CLI dispatch (Python returns None).
	BuildExecArgs(prompt, model string, outputJSON bool) []string
	// BuildCommandInvocation ports build_command_invocation.
	BuildCommandInvocation(name, args string) string
	// PostProcessSkillContent ports post_process_skill_content.
	PostProcessSkillContent(content string) string
	// StaleCleanupExclusions ports stale_cleanup_exclusions (a set → map[string]bool).
	StaleCleanupExclusions() map[string]bool
	// Setup ports setup(); self is the concrete instance for override dispatch.
	Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error)
	// Teardown ports teardown().
	Teardown(root string, m *manifest.IntegrationManifest, force bool) (removed, skipped []string, err error)
}

// Base ports the non-abstract portion of IntegrationBase: the default method
// implementations plus the shared setup primitives. Concrete format structs
// embed Base and supply their own Setup (and, where Python overrides them,
// CommandFilename / BuildExecArgs / BuildCommandInvocation /
// PostProcessSkillContent).
//
// NOTE: the field is named Info rather than Meta because Go forbids a struct
// field and a method (Meta()) sharing a name; Meta() returns Info.
type Base struct {
	Info *agents.IntegrationMeta
}

// Meta ports access to the class-level config/registrar metadata.
func (b *Base) Meta() *agents.IntegrationMeta { return b.Info }

// Key ports IntegrationBase.key.
func (b *Base) Key() string { return b.Info.Key }

// Options ports IntegrationBase.options() — the declared CLI options, sourced
// from the registry metadata.
func (b *Base) Options() []agents.IntegrationOption { return b.Info.Options }

// EffectiveInvokeSeparator ports the default effective_invoke_separator, which
// ignores parsed_options and returns the class-level invoke_separator.
func (b *Base) EffectiveInvokeSeparator(parsed map[string]any) string {
	return b.Info.InvokeSeparator
}

// CommandFilename ports the default command_filename: “speckit.<stem>.md“.
func (b *Base) CommandFilename(stem string) string {
	return "speckit." + stem + ".md"
}

// BuildExecArgs ports the default build_exec_args, which returns None (nil).
func (b *Base) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	return nil
}

// BuildCommandInvocation ports IntegrationBase.build_command_invocation.
//
// The separator is hard-coded to "." here (matching Python); SkillsIntegration
// overrides this method to use hyphens.
func (b *Base) BuildCommandInvocation(name, args string) string {
	stem := name
	stem = strings.TrimPrefix(stem, "speckit.")
	invocation := "/speckit." + stem
	if args != "" {
		invocation = invocation + " " + args
	}
	return invocation
}

// PostProcessSkillContent ports the base (no-op) behaviour: content unchanged.
// SkillsIntegration overrides this to inject the hook-command note.
func (b *Base) PostProcessSkillContent(content string) string { return content }

// StaleCleanupExclusions ports the default stale_cleanup_exclusions: empty set.
func (b *Base) StaleCleanupExclusions() map[string]bool { return map[string]bool{} }

// Teardown ports teardown(): delegates to manifest.Uninstall.
func (b *Base) Teardown(root string, m *manifest.IntegrationManifest, force bool) (removed, skipped []string, err error) {
	return m.Uninstall(root, force)
}

// resolveExecutable ports _resolve_executable.
//
// Checks SPECKIT_INTEGRATION_<KEY>_EXECUTABLE (key upper-cased, hyphens →
// underscores) and falls back to the integration key when unset or blank.
func (b *Base) resolveExecutable() string {
	envName := "SPECKIT_INTEGRATION_" + envKeySegment(b.Info.Key) + "_EXECUTABLE"
	override := strings.TrimSpace(os.Getenv(envName))
	if override != "" {
		return override
	}
	return b.Info.Key
}

// applyExtraArgsEnvVar ports _apply_extra_args_env_var: append the tokens from
// SPECKIT_INTEGRATION_<KEY>_EXTRA_ARGS (POSIX-split) to args.
//
// Deviation: Python raises ValueError on an unparseable value. The Integration
// method signatures return []string with no error, so this mirrors Python's
// crash by panicking with the same message rather than silently dropping the
// value.
func (b *Base) applyExtraArgsEnvVar(args []string) []string {
	envName := "SPECKIT_INTEGRATION_" + envKeySegment(b.Info.Key) + "_EXTRA_ARGS"
	extra := strings.TrimSpace(os.Getenv(envName))
	if extra == "" {
		return args
	}
	tokens, err := shlexSplit(extra)
	if err != nil {
		panic(fmt.Sprintf(
			"%s is not parseable as a POSIX-quoted command line "+
				"(value: %q). shlex reported: %s. "+
				"Use single or double quotes to group multi-word values, e.g. "+
				"%s='--flag \"value with spaces\"'.",
			envName, extra, err, envName,
		))
	}
	return append(args, tokens...)
}

// envKeySegment ports “key.upper().replace('-', '_')“.
func envKeySegment(key string) string {
	return strings.ReplaceAll(strings.ToUpper(key), "-", "_")
}

// DispatchCommand ports dispatch_command. self supplies the (possibly
// overridden) build_command_invocation / build_exec_args.
func (b *Base) DispatchCommand(self Integration, commandName, args string, opts DispatchOpts) (DispatchResult, error) {
	prompt := self.BuildCommandInvocation(commandName, args)
	// When streaming, request text output (output_json = not stream).
	execArgs := self.BuildExecArgs(prompt, opts.Model, !opts.Stream)
	if execArgs == nil {
		return DispatchResult{}, fmt.Errorf(
			"Integration '%s' does not support CLI dispatch. "+
				"Override build_exec_args() to enable it.",
			b.Info.Key,
		)
	}

	// Resolve via LookPath so .cmd/.bat shims work (mirrors shutil.which).
	if resolved, err := exec.LookPath(execArgs[0]); err == nil {
		execArgs = append([]string{resolved}, execArgs[1:]...)
	}

	cmd := exec.Command(execArgs[0], execArgs[1:]...)
	if opts.ProjectRoot != "" {
		cmd.Dir = opts.ProjectRoot
	}

	if opts.Stream {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		err := cmd.Run()
		return DispatchResult{ExitCode: exitCode(err), Stdout: "", Stderr: ""}, nil
	}

	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return DispatchResult{
		ExitCode: exitCode(err),
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
	}, nil
}

// exitCode extracts a process exit code from an exec error.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return 1
}

// ------------------------------------------------------------------
// Shared setup primitives (ported one-for-one from IntegrationBase).
// ------------------------------------------------------------------

// ListCommandTemplates ports list_command_templates: the ordered command
// template file names (e.g. "plan.md") from the embedded commands/ directory,
// sorted by (core rank, name). Reads via assets.CorePack() instead of a
// filesystem path.
func ListCommandTemplates() ([]string, error) {
	entries, err := fs.ReadDir(assets.CorePack(), "commands")
	if err != nil {
		return nil, nil // no commands dir → empty (mirrors returning [])
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		ri := rankOf(stemOf(names[i]))
		rj := rankOf(stemOf(names[j]))
		if ri != rj {
			return ri < rj
		}
		return names[i] < names[j]
	})
	return names, nil
}

func rankOf(stem string) int {
	if r, ok := coreCommandTemplateRank[stem]; ok {
		return r
	}
	return len(coreCommandTemplateOrder)
}

// stemOf returns the file stem (name without the final ".md" extension).
func stemOf(name string) string {
	return strings.TrimSuffix(name, ".md")
}

// ReadCommandTemplate ports reading a command template file, from the embedded
// assets rather than a path.
func ReadCommandTemplate(name string) ([]byte, error) {
	return fs.ReadFile(assets.CorePack(), "commands/"+name)
}

// CommandsDest ports commands_dest: <root>/<folder>/<commands_subdir>.
func (b *Base) CommandsDest(root string) (string, error) {
	folder := b.Info.Config.Folder
	if folder == "" {
		return "", fmt.Errorf(
			"%s.config is missing required 'folder' entry.", b.Info.Key)
	}
	subdir := b.Info.Config.CommandsSubdir
	if subdir == "" {
		subdir = "commands"
	}
	return filepath.Join(root, folder, subdir), nil
}

// WriteFileAndRecord ports write_file_and_record: normalise CRLF, write bytes,
// record in the manifest. Returns the destination path.
func WriteFileAndRecord(content, dest, root string, m *manifest.IntegrationManifest) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
		return "", err
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if err := os.WriteFile(dest, []byte(normalized), 0o666); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, dest)
	if err != nil {
		return "", err
	}
	if err := m.RecordExisting(filepath.ToSlash(rel), false); err != nil {
		return "", err
	}
	return dest, nil
}

// InstallScripts ports install_scripts. No integration in the Python source
// ships a scripts/ sibling directory, so integration_scripts_dir() is always
// None there and install_scripts always returns []. The current embedded
// assets carry no per-integration scripts either, so this returns nil.
// Per-agent structs may override this once such assets exist.
func (b *Base) InstallScripts(root string, m *manifest.IntegrationManifest) ([]string, error) {
	return nil, nil
}

// ResolveCommandRefs ports resolve_command_refs: replace
// “__SPECKIT_COMMAND_<NAME>__“ placeholders with slash-command invocations
// joined by separator.
func ResolveCommandRefs(content, separator string) string {
	return commandRefRe.ReplaceAllStringFunc(content, func(match string) string {
		sub := commandRefRe.FindStringSubmatch(match)
		name := strings.ToLower(sub[1])
		return "/speckit" + separator + strings.ReplaceAll(name, "_", separator)
	})
}

var commandRefRe = regexp.MustCompile(`__SPECKIT_COMMAND_([A-Z][A-Z0-9_]*)__`)

// ProcessTemplate ports process_template: the 8-step release-script pipeline
// that turns a raw command template into agent-ready content.
func ProcessTemplate(content, agentName, scriptType, argPlaceholder, invokeSeparator string) string {
	// 1. Extract scripts.<script_type> command from frontmatter.
	scriptCommand := ""
	scriptPattern := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(scriptType) + `:\s*(.+)$`)
	inScripts := false
	for _, line := range splitLines(content) {
		if strings.TrimSpace(line) == "scripts:" {
			inScripts = true
			continue
		}
		if inScripts && line != "" && !firstRuneIsSpace(line) {
			inScripts = false
		}
		if inScripts {
			if m := scriptPattern.FindStringSubmatch(line); m != nil {
				scriptCommand = strings.TrimSpace(m[1])
				break
			}
		}
	}

	// 2. Replace {SCRIPT}.
	if scriptCommand != "" {
		content = strings.ReplaceAll(content, "{SCRIPT}", scriptCommand)
	}

	// 3. Strip scripts: section from frontmatter.
	lines := splitKeepends(content)
	var out []string
	inFrontmatter := false
	skipSection := false
	dashCount := 0
	for _, line := range lines {
		stripped := strings.TrimRight(line, "\n\r")
		if stripped == "---" {
			dashCount++
			inFrontmatter = dashCount == 1
			skipSection = false
			out = append(out, line)
			continue
		}
		if inFrontmatter {
			if stripped == "scripts:" {
				skipSection = true
				continue
			}
			if skipSection {
				if len(line) > 0 && firstRuneIsSpace(line) {
					continue // skip indented content under scripts
				}
				skipSection = false
			}
		}
		out = append(out, line)
	}
	content = strings.Join(out, "")

	// 4. Replace {ARGS} and $ARGUMENTS.
	content = strings.ReplaceAll(content, "{ARGS}", argPlaceholder)
	content = strings.ReplaceAll(content, "$ARGUMENTS", argPlaceholder)

	// 5. Replace __AGENT__.
	content = strings.ReplaceAll(content, "__AGENT__", agentName)

	// 6. Rewrite project-relative paths (shared with CommandRegistrar).
	content = registrar.RewriteProjectRelativePaths(content)

	// 8. Replace __SPECKIT_COMMAND_<NAME>__ with invocation strings.
	content = ResolveCommandRefs(content, invokeSeparator)

	return content
}

// firstRuneIsSpace mimics Python “s[0].isspace()“ / “s[0:1].isspace()“ for
// a non-empty string.
func firstRuneIsSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

// splitKeepends mimics str.splitlines(keepends=True) for \n, \r\n and \r.
func splitKeepends(s string) []string {
	var out []string
	i, n, start := 0, len(s), 0
	for i < n {
		switch s[i] {
		case '\n':
			out = append(out, s[start:i+1])
			i++
			start = i
		case '\r':
			if i+1 < n && s[i+1] == '\n' {
				out = append(out, s[start:i+2])
				i += 2
			} else {
				out = append(out, s[start:i+1])
				i++
			}
			start = i
		default:
			i++
		}
	}
	if start < n {
		out = append(out, s[start:])
	}
	return out
}

// splitLines mimics str.splitlines() (no keepends).
func splitLines(s string) []string {
	ke := splitKeepends(s)
	out := make([]string, len(ke))
	for i, l := range ke {
		out[i] = strings.TrimRight(l, "\r\n")
	}
	return out
}

// resolveProjectRootChecks ports the shared preamble in every format setup():
// verify manifest.project_root matches project_root.resolve() and that the
// destination does not escape the project root. Returns the resolved root and
// the (already-computed) resolved dest.
func resolveProjectRootChecks(root, dest, destLabel string, m *manifest.IntegrationManifest) (string, error) {
	rootResolved := resolveAbs(root)
	if m.ProjectRoot() != rootResolved {
		return "", fmt.Errorf(
			"manifest.project_root (%s) does not match project_root (%s)",
			m.ProjectRoot(), rootResolved)
	}
	destResolved := resolveAbs(dest)
	rel, err := filepath.Rel(rootResolved, destResolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf(
			"%s destination %s escapes project root %s",
			destLabel, destResolved, rootResolved)
	}
	return destResolved, nil
}

// resolveAbs mimics Path.resolve(): absolute + symlink-resolved where possible.
func resolveAbs(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}
