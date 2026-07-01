// This file ports integrations/copilot/__init__.py — GitHub Copilot in VS Code.
//
// Copilot extends IntegrationBase directly (not one of the format bases) and
// has several unique behaviours:
//   - Commands use the “.agent.md“ extension (not “.md“).
//   - Each command gets a companion “.prompt.md“ file in “.github/prompts/“.
//   - Installs “.vscode/settings.json“ with prompt-file recommendations.
//   - When “--skills“ is passed, commands are scaffolded as
//     “speckit-<name>/SKILL.md“ under “.github/skills/“ instead.
package integrations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// CopilotIntegration ports the CopilotIntegration Python class.
//
// skillsMode ports the mutable “_skills_mode“ flag set by setup(): it selects
// the active scaffolding mode and is read by BuildCommandInvocation /
// EffectiveInvokeSeparator / DispatchCommand.
type CopilotIntegration struct {
	Base
	skillsMode bool
}

func init() {
	RegisterOverride("copilot", func(m *agents.IntegrationMeta) Integration {
		return &CopilotIntegration{Base: Base{Info: m}}
	})
}

// copilotExecutable ports _copilot_executable: copilot.cmd on Windows,
// copilot elsewhere.
func copilotExecutable() string {
	if runtime.GOOS == "windows" {
		return "copilot.cmd"
	}
	return "copilot"
}

// copilotWarn emits a non-fatal warning to stderr, mirroring Python's
// warnings.warn / logging.warning (the exact logging-module text is not
// reproduced).
func copilotWarn(msg string) { fmt.Fprintln(os.Stderr, msg) }

// copilotAllowAll ports _allow_all: SPECKIT_COPILOT_ALLOW_ALL_TOOLS wins (any
// value other than "0" enables — including empty), then the deprecated
// SPECKIT_ALLOW_ALL_TOOLS, else default-enabled. Uses presence semantics
// (os.LookupEnv) to match Python's “os.environ.get(...) is not None“.
func copilotAllowAll() bool {
	if v, ok := os.LookupEnv("SPECKIT_COPILOT_ALLOW_ALL_TOOLS"); ok {
		return v != "0"
	}
	if v, ok := os.LookupEnv("SPECKIT_ALLOW_ALL_TOOLS"); ok {
		copilotWarn("SPECKIT_ALLOW_ALL_TOOLS is deprecated; " +
			"use SPECKIT_COPILOT_ALLOW_ALL_TOOLS instead.")
		return v != "0"
	}
	return true
}

// copilotTruthy ports Python's bool(...) coercion for the parsed --skills value.
func copilotTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	default:
		return true
	}
}

// copilotResolveExecutable ports CopilotIntegration._resolve_executable:
// SPECKIT_INTEGRATION_COPILOT_EXECUTABLE (stripped) then the platform default.
func (c *CopilotIntegration) copilotResolveExecutable() string {
	override := strings.TrimSpace(os.Getenv("SPECKIT_INTEGRATION_COPILOT_EXECUTABLE"))
	if override != "" {
		return override
	}
	return copilotExecutable()
}

// EffectiveInvokeSeparator ports effective_invoke_separator: "-" in skills mode,
// otherwise the class-level separator (".").
func (c *CopilotIntegration) EffectiveInvokeSeparator(parsed map[string]any) string {
	if parsed != nil {
		if v, ok := parsed["skills"]; ok && copilotTruthy(v) {
			return "-"
		}
	}
	if c.skillsMode {
		return "-"
	}
	return c.Info.InvokeSeparator
}

// BuildExecArgs ports build_exec_args: “copilot -p <prompt>“ plus --yolo (when
// allow-all is enabled), --model and --output-format json.
func (c *CopilotIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	args := []string{c.copilotResolveExecutable(), "-p", prompt}
	args = c.applyExtraArgsEnvVar(args)
	if copilotAllowAll() {
		args = append(args, "--yolo")
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if outputJSON {
		args = append(args, "--output-format", "json")
	}
	return args
}

// BuildCommandInvocation ports build_command_invocation. Default mode: agents
// are not slash-commands, so the args are returned verbatim as the prompt.
// Skills mode: “/speckit-<stem>“ slash-command dispatch.
func (c *CopilotIntegration) BuildCommandInvocation(name, args string) string {
	if c.skillsMode {
		stem := strings.TrimPrefix(name, "speckit.")
		invocation := "/speckit-" + strings.ReplaceAll(stem, ".", "-")
		if args != "" {
			invocation = invocation + " " + args
		}
		return invocation
	}
	return args
}

// CommandFilename ports command_filename: Copilot commands use “.agent.md“.
func (c *CopilotIntegration) CommandFilename(stem string) string {
	return "speckit." + stem + ".agent.md"
}

// StaleCleanupExclusions ports stale_cleanup_exclusions: protect
// “.vscode/settings.json“ from upgrade stale-deletion.
func (c *CopilotIntegration) StaleCleanupExclusions() map[string]bool {
	return map[string]bool{".vscode/settings.json": true}
}

// PostProcessSkillContent ports post_process_skill_content: delegates to the
// SkillsIntegration behaviour (inject the dot-to-hyphen hook-command note). The
// “mode:“ frontmatter field is intentionally omitted (VS Code Copilot Agent
// Skills do not support it).
func (c *CopilotIntegration) PostProcessSkillContent(content string) string {
	return injectHookCommandNote(content)
}

// DispatchCommand ports dispatch_command: Copilot “.agent.md“ files are
// agents (selected with “--agent speckit.<stem>“), not slash-commands. In
// skills mode the prompt carries the “/speckit-<stem>“ invocation instead.
//
// This shadows Base.DispatchCommand because the decomposed base flow cannot add
// the “--agent“ flag nor detect skills mode from the project layout.
func (c *CopilotIntegration) DispatchCommand(self Integration, commandName, args string, opts DispatchOpts) (DispatchResult, error) {
	stem := strings.TrimPrefix(commandName, "speckit.")

	// Detect skills mode from project layout when not set via setup().
	skillsMode := c.skillsMode
	if !skillsMode && opts.ProjectRoot != "" {
		skillsDir := filepath.Join(opts.ProjectRoot, ".github", "skills")
		if fi, err := os.Stat(skillsDir); err == nil && fi.IsDir() {
			matches, _ := filepath.Glob(filepath.Join(skillsDir, "speckit-*"))
			for _, d := range matches {
				di, derr := os.Stat(d)
				if derr != nil || !di.IsDir() {
					continue
				}
				if si, serr := os.Stat(filepath.Join(d, "SKILL.md")); serr == nil && si.Mode().IsRegular() {
					skillsMode = true
					break
				}
			}
		}
	}

	var prompt, agentName string
	if skillsMode {
		prompt = "/speckit-" + strings.ReplaceAll(stem, ".", "-")
		if args != "" {
			prompt = prompt + " " + args
		}
	} else {
		agentName = "speckit." + stem
		prompt = args
	}

	cliArgs := []string{c.copilotResolveExecutable(), "-p", prompt}
	cliArgs = c.applyExtraArgsEnvVar(cliArgs)
	if !skillsMode {
		cliArgs = append(cliArgs, "--agent", agentName)
	}
	if copilotAllowAll() {
		cliArgs = append(cliArgs, "--yolo")
	}
	if opts.Model != "" {
		cliArgs = append(cliArgs, "--model", opts.Model)
	}
	if !opts.Stream {
		cliArgs = append(cliArgs, "--output-format", "json")
	}

	if resolved, err := exec.LookPath(cliArgs[0]); err == nil {
		cliArgs = append([]string{resolved}, cliArgs[1:]...)
	}

	cmd := exec.Command(cliArgs[0], cliArgs[1:]...)
	if opts.ProjectRoot != "" {
		cmd.Dir = opts.ProjectRoot
	}

	if opts.Stream {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		err := cmd.Run()
		return DispatchResult{ExitCode: exitCode(err)}, nil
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

// Setup ports setup(): dispatch to skills or default scaffolding based on the
// parsed --skills option, recording the active mode in skillsMode.
func (c *CopilotIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	skills := false
	if opts.Parsed != nil {
		if v, ok := opts.Parsed["skills"]; ok {
			skills = copilotTruthy(v)
		}
	}
	c.skillsMode = skills
	if skills {
		return c.setupSkills(self, root, m, opts)
	}
	return c.setupDefault(self, root, m, opts)
}

// setupDefault ports _setup_default: .agent.md commands + companion .prompt.md
// files + a .vscode/settings.json copy/merge.
func (c *CopilotIntegration) setupDefault(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	templates, err := ListCommandTemplates()
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, nil
	}

	dest, err := c.CommandsDest(root)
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
	argPlaceholder := c.Info.Registrar.Args
	if argPlaceholder == "" {
		argPlaceholder = "$ARGUMENTS"
	}

	var created []string

	// 1. Process and write command files as .agent.md.
	for _, name := range templates {
		raw, err := ReadCommandTemplate(name)
		if err != nil {
			return nil, err
		}
		processed := ProcessTemplate(string(raw), c.Info.Key, scriptType, argPlaceholder, ".")
		dstName := self.CommandFilename(stemOf(name))
		dstFile, err := WriteFileAndRecord(processed, filepath.Join(destResolved, dstName), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, dstFile)
	}

	// 2. Generate companion .prompt.md files.
	promptsDir := filepath.Join(root, ".github", "prompts")
	for _, name := range templates {
		cmdName := "speckit." + stemOf(name)
		promptContent := "---\nagent: " + cmdName + "\n---\n"
		promptFile, err := WriteFileAndRecord(
			promptContent, filepath.Join(promptsDir, cmdName+".prompt.md"), root, m)
		if err != nil {
			return nil, err
		}
		created = append(created, promptFile)
	}

	// 3. Write .vscode/settings.json (copy when absent, merge when present).
	if settings, ok := copilotVSCodeSettings(); ok {
		dstSettings := filepath.Join(root, ".vscode", "settings.json")
		if err := os.MkdirAll(filepath.Dir(dstSettings), 0o777); err != nil {
			return nil, err
		}
		if _, statErr := os.Stat(dstSettings); statErr == nil {
			// Merge into existing — don't track (can't safely remove the
			// user's settings file on uninstall).
			if err := copilotMergeVSCodeSettings(settings, dstSettings); err != nil {
				return nil, err
			}
		} else {
			// Raw copy (shutil.copy2 semantics — no CRLF normalisation).
			if err := os.WriteFile(dstSettings, settings, 0o666); err != nil {
				return nil, err
			}
			rel, err := filepath.Rel(root, dstSettings)
			if err != nil {
				return nil, err
			}
			if err := m.RecordExisting(filepath.ToSlash(rel), false); err != nil {
				return nil, err
			}
			created = append(created, dstSettings)
		}
	}

	return created, nil
}

// setupSkills ports _setup_skills: delegate to a skills helper (rooted at
// .github/skills), then re-apply Copilot skill post-processing.
func (c *CopilotIntegration) setupSkills(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	helper := &SkillsIntegration{Base{Info: copilotSkillsHelperMeta(c.Info)}}
	created, err := helper.Setup(helper, root, m, opts)
	if err != nil {
		return nil, err
	}

	skillsDir, err := helper.skillsDest(root)
	if err != nil {
		return nil, err
	}
	skillsDirResolved := resolveAbs(skillsDir)

	for _, path := range created {
		rel, rerr := filepath.Rel(skillsDirResolved, resolveAbs(path))
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if filepath.Base(path) != "SKILL.md" {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		updated := self.PostProcessSkillContent(string(content))
		if updated != string(content) {
			if err := os.WriteFile(path, []byte(updated), 0o666); err != nil {
				return nil, err
			}
			relKey, err := filepath.Rel(root, path)
			if err != nil {
				return nil, err
			}
			if err := m.RecordExisting(filepath.ToSlash(relKey), false); err != nil {
				return nil, err
			}
		}
	}

	return created, nil
}

// copilotSkillsHelperMeta ports _CopilotSkillsHelper's class attributes: a
// Copilot meta redirected to the “.github/skills“ layout.
func copilotSkillsHelperMeta(m *agents.IntegrationMeta) *agents.IntegrationMeta {
	cp := *m
	cp.Config.CommandsSubdir = "skills"
	cp.Registrar.Dir = ".github/skills"
	cp.Registrar.Format = "markdown"
	cp.Registrar.Args = "$ARGUMENTS"
	cp.Registrar.Extension = "/SKILL.md"
	cp.InvokeSeparator = "-"
	return &cp
}

// copilotVSCodeSettings ports _vscode_settings_path: the bundled
// vscode-settings.json template, read from the embedded shared templates dir.
func copilotVSCodeSettings() ([]byte, bool) {
	data, err := fs.ReadFile(assets.CorePack(), "templates/vscode-settings.json")
	if err != nil {
		return nil, false
	}
	return data, true
}

// copilotMergeVSCodeSettings ports _merge_vscode_settings: merge missing
// top-level keys (and, for dict values, missing sub-keys) from the bundled
// template into an existing settings file, preserving order and Python
// json.dumps(indent=4) formatting.
func copilotMergeVSCodeSettings(src []byte, dstPath string) error {
	dstBytes, err := os.ReadFile(dstPath)
	if err != nil {
		copilotWarn(fmt.Sprintf(
			"Could not read %s. Skipping settings merge to preserve existing file.\n"+
				"Please add the following settings manually:\n%s",
			dstPath, string(src)))
		return nil
	}

	existing, perr := copilotParseJSON(dstBytes)
	if perr != nil {
		copilotWarn(fmt.Sprintf(
			"Could not parse %s (may contain JSONC comments). "+
				"Skipping settings merge to preserve existing file.\n"+
				"Please add the following settings manually:\n%s",
			dstPath, string(src)))
		return nil
	}

	newSettings, nerr := copilotParseJSON(src)
	if nerr != nil {
		return nil
	}

	existingObj, ok1 := existing.(*copilotJSONObject)
	newObj, ok2 := newSettings.(*copilotJSONObject)
	if !ok1 || !ok2 {
		copilotWarn(fmt.Sprintf(
			"Skipping settings merge: %s or template is not a JSON object.", dstPath))
		return nil
	}

	changed := false
	for _, key := range newObj.keys {
		value := newObj.m[key]
		if _, exists := existingObj.m[key]; !exists {
			existingObj.set(key, value)
			changed = true
			continue
		}
		ev, evOk := existingObj.m[key].(*copilotJSONObject)
		vv, vvOk := value.(*copilotJSONObject)
		if evOk && vvOk {
			for _, subKey := range vv.keys {
				if _, sub := ev.m[subKey]; !sub {
					ev.set(subKey, vv.m[subKey])
					changed = true
				}
			}
		}
	}

	if !changed {
		return nil
	}

	out := copilotDumpsJSON(existing, 0) + "\n"
	return os.WriteFile(dstPath, []byte(out), 0o666)
}

// -- Ordered, Python-compatible JSON model (for the settings merge) -----------

// copilotJSONObject is an insertion-ordered JSON object so the merged output
// preserves key order like a Python dict.
type copilotJSONObject struct {
	keys []string
	m    map[string]any
}

func (o *copilotJSONObject) set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

// copilotParseJSON decodes JSON preserving object key order (numbers kept as
// json.Number). Returns an error on trailing data, mirroring json.loads.
func copilotParseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := copilotParseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("invalid JSON: trailing data")
		}
		return nil, err
	}
	return v, nil
}

func copilotParseValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return t, nil // string, json.Number, bool, or nil
	}
	switch delim {
	case '{':
		obj := &copilotJSONObject{m: map[string]any{}}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := kt.(string)
			if !ok {
				return nil, fmt.Errorf("invalid JSON: non-string object key")
			}
			val, err := copilotParseValue(dec)
			if err != nil {
				return nil, err
			}
			obj.set(key, val)
		}
		if _, err := dec.Token(); err != nil { // consume '}'
			return nil, err
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			val, err := copilotParseValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if _, err := dec.Token(); err != nil { // consume ']'
			return nil, err
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("invalid JSON: unexpected token")
	}
}

// copilotDumpsJSON renders v like Python's json.dumps(v, indent=4): 4-space
// indent, “": "“ / “","“ separators, ensure_ascii escaping.
func copilotDumpsJSON(v any, level int) string {
	var b strings.Builder
	copilotWriteJSON(&b, v, level)
	return b.String()
}

func copilotWriteJSON(b *strings.Builder, v any, level int) {
	switch val := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if val {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(copilotEscapeJSONString(val))
	case json.Number:
		b.WriteString(val.String())
	case []any:
		if len(val) == 0 {
			b.WriteString("[]")
			return
		}
		pad := strings.Repeat(" ", 4*(level+1))
		b.WriteString("[\n")
		for i, item := range val {
			b.WriteString(pad)
			copilotWriteJSON(b, item, level+1)
			if i < len(val)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat(" ", 4*level))
		b.WriteString("]")
	case *copilotJSONObject:
		if len(val.keys) == 0 {
			b.WriteString("{}")
			return
		}
		pad := strings.Repeat(" ", 4*(level+1))
		b.WriteString("{\n")
		for i, k := range val.keys {
			b.WriteString(pad)
			b.WriteString(copilotEscapeJSONString(k))
			b.WriteString(": ")
			copilotWriteJSON(b, val.m[k], level+1)
			if i < len(val.keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat(" ", 4*level))
		b.WriteString("}")
	default:
		b.WriteString("null")
	}
}

// copilotEscapeJSONString ports Python's ensure_ascii=True string encoding:
// short escapes for \b \f \n \r \t, \uXXXX for other control chars, all
// non-ASCII (>= 0x80) and 0x7f, with surrogate pairs for astral runes.
func copilotEscapeJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			switch {
			case r >= 0x20 && r <= 0x7e:
				b.WriteRune(r)
			case r <= 0xffff:
				fmt.Fprintf(&b, `\u%04x`, r)
			default:
				r -= 0x10000
				hi := 0xd800 + (r >> 10)
				lo := 0xdc00 + (r & 0x3ff)
				fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
