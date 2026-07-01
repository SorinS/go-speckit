// This file ports src/specify_cli/commands/init.py — the `specify init`
// command — plus the two __init__.py helpers it depends on that are not already
// available elsewhere (ensure_executable_scripts, _print_cli_warning) and the
// SKILL_DESCRIPTIONS table.
//
// Faithful-port adaptation notes:
//
//   - Python drives the StepTracker inside a transient rich.live.Live region.
//     There is no Live helper in internal/console, so — as the ported `check`
//     command already does — the tracker's final state is rendered once at the
//     end (matching the transient=True post-Live reprint). Intermediate frames
//     are not animated.
//   - console.Panel does not render Rich border colors and applies (1,2)
//     padding, so the red/yellow/cyan/magenta borders and the default-padded
//     Failure/Debug panels are not reproduced byte-for-byte; the colored title
//     markup is preserved.
//   - --preset installs via internal/presets (local dir, bundled/embedded, or
//     catalog), mirroring init.py's preset block; failures emit the same
//     _print_cli_warning diagnostic and never fail init.
//   - init.py performs no git init, so neither does this port.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/extensions"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/sorins/go-speckit/internal/presets"
	"github.com/sorins/go-speckit/internal/sharedinfra"
	"github.com/sorins/go-speckit/internal/util"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/sorins/go-speckit/internal/workflows"
	"github.com/spf13/cobra"
)

// SkillDescriptions ports SKILL_DESCRIPTIONS from __init__.py — kept for
// backward compatibility with presets and extensions. Rendered here as an
// ordered slice so any iteration matches the Python dict's insertion order.
var SkillDescriptions = []struct{ Name, Description string }{
	{"specify", "Create or update feature specifications from natural language descriptions."},
	{"plan", "Generate technical implementation plans from feature specifications."},
	{"tasks", "Break down implementation plans into actionable task lists."},
	{"implement", "Execute all tasks from the task breakdown to build the feature."},
	{"converge", "Assess the codebase against spec.md, plan.md, and tasks.md and append remaining work as new tasks."},
	{"analyze", "Perform cross-artifact consistency analysis across spec.md, plan.md, and tasks.md."},
	{"clarify", "Structured clarification workflow for underspecified requirements."},
	{"constitution", "Create or update project governing principles and development guidelines."},
	{"checklist", "Generate custom quality checklists for validating requirements completeness and clarity."},
	{"taskstoissues", "Convert tasks from tasks.md into GitHub issues."},
}

// stdinIsInteractive ports _stdin_is_interactive: sys.stdin.isatty().
func stdinIsInteractive() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// promptConfirm mirrors typer.confirm(question) with default False: it prints
// "<question> [y/N]: " and treats "y"/"yes" (case-insensitive) as True and
// everything else (including an empty response) as False.
func promptConfirm(question string) bool {
	fmt.Fprintf(os.Stdout, "%s [y/N]: ", question)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

// newInitCmd ports the `init` command from commands/init.py.
func newInitCmd() *cobra.Command {
	var (
		scriptType         string
		ignoreAgentTools   bool
		here               bool
		force              bool
		skipTLS            bool
		debug              bool
		githubToken        string
		offline            bool
		preset             string
		integrationFlag    string
		integrationOptions string
	)

	cmd := &cobra.Command{
		Use:   "init [project_name]",
		Short: "Initialize a new Specify project.",
		Long: `Initialize a new Specify project.

Project files are scaffolded from assets bundled inside the specify-cli
package, so initialization does not need network access and templates
match the installed CLI version.

This command will:
1. Check that required tools are installed
2. Let you choose your coding agent integration, or default to Copilot
   in non-interactive sessions
3. Install bundled Spec Kit templates, scripts, workflow, and shared
   project infrastructure
4. Set up coding agent integration commands and optional presets`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var projectName string
			if len(args) > 0 {
				projectName = args[0]
			}

			// raw_options pointer: nil (== None) unless the flag was provided.
			var rawOptionsPtr *string
			if cmd.Flags().Changed("integration-options") {
				rawOptionsPtr = &integrationOptions
			}

			console.ShowBanner()

			var resolvedIntegration integrations.Integration

			if integrationFlag != "" {
				resolvedIntegration = integrations.For(integrationFlag)
				if resolvedIntegration == nil {
					console.Print(fmt.Sprintf("[red]Error:[/red] Unknown integration: '%s'", integrationFlag))
					available := strings.Join(integrations.Keys(), ", ")
					console.Print(fmt.Sprintf("[yellow]Available integrations:[/yellow] %s", available))
					return errExit(1)
				}
			}

			if projectName == "." {
				here = true
				projectName = ""
			}

			if here && projectName != "" {
				console.Print("[red]Error:[/red] Cannot specify both project name and --here flag")
				return errExit(1)
			}

			if !here && projectName == "" {
				console.Print("[red]Error:[/red] Must specify either a project name, use '.' for current directory, or use --here flag")
				return errExit(1)
			}

			// Path.cwd() returns the resolved physical working directory on POSIX;
			// resolve here so the manifest's resolved project_root matches.
			rawCwd, _ := os.Getwd()
			cwd := resolveAbs(rawCwd)

			var projectPath string
			dirExistedBefore := false
			if here {
				projectName = filepath.Base(cwd)
				projectPath = cwd
				dirExistedBefore = true

				existing, _ := os.ReadDir(projectPath)
				if len(existing) > 0 {
					console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] Current directory is not empty (%d items)", len(existing)))
					console.Print("[yellow]Template files will be merged with existing content and may overwrite existing files[/yellow]")
					if force {
						console.Print("[cyan]--force supplied: skipping confirmation and proceeding with merge[/cyan]")
					} else {
						if !promptConfirm("Do you want to continue?") {
							console.Print("[yellow]Operation cancelled[/yellow]")
							return nil
						}
					}
				}
			} else {
				projectPath = resolveAbs(projectName)
				_, statErr := os.Stat(projectPath)
				dirExistedBefore = statErr == nil
				if statErr == nil {
					fi, _ := os.Stat(projectPath)
					if fi != nil && !fi.IsDir() {
						console.Print(fmt.Sprintf("[red]Error:[/red] '%s' exists but is not a directory.", projectName))
						return errExit(1)
					}
					existing, _ := os.ReadDir(projectPath)
					if force {
						if len(existing) > 0 {
							console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] Directory '%s' is not empty (%d items)", projectName, len(existing)))
							console.Print("[yellow]Template files will be merged with existing content and may overwrite existing files[/yellow]")
						}
						console.Print(fmt.Sprintf("[cyan]--force supplied: merging into existing directory '[cyan]%s[/cyan]'[/cyan]", projectName))
					} else {
						console.Println()
						console.Print(console.Panel("[red]Directory Conflict[/red]", []string{
							fmt.Sprintf("Directory already exists: '[cyan]%s[/cyan]'", projectName),
							"Please choose a different project name or remove the existing directory.",
							"Use [bold]--force[/bold] to merge into the existing directory.",
						}))
						return errExit(1)
					}
				}
			}

			var selectedAI string
			if integrationFlag != "" {
				if agents.Get(integrationFlag) == nil {
					console.Print(fmt.Sprintf("[red]Error:[/red] Invalid integration '%s'. Choose from: %s",
						integrationFlag, strings.Join(agentConfigKeys(), ", ")))
					return errExit(1)
				}
				selectedAI = integrationFlag
			} else if !stdinIsInteractive() {
				console.Print(fmt.Sprintf("[dim]Non-interactive session detected: defaulting to '%s'. "+
					"Use --integration to choose a different agent.[/dim]", agents.DefaultInitIntegration))
				selectedAI = agents.DefaultInitIntegration
			} else {
				choice, err := console.SelectWithArrows(
					agentChoices(),
					"Choose your coding agent integration:",
					agents.DefaultInitIntegration,
				)
				if err != nil {
					return errExit(1)
				}
				selectedAI = choice
			}

			if integrationFlag == "" {
				resolvedIntegration = integrations.For(selectedAI)
				if resolvedIntegration == nil {
					console.Print(fmt.Sprintf("[red]Error:[/red] Unknown agent '%s'", selectedAI))
					return errExit(1)
				}
			}

			if selectedAI == "generic" && integrationOptions == "" {
				console.Print("[red]Error:[/red] --integration generic requires --integration-options with --commands-dir")
				console.Print(`[dim]Example: specify init my-project --integration generic --integration-options="--commands-dir .myagent/commands/"[/dim]`)
				return errExit(1)
			}

			setupLines := []string{
				"[cyan]Specify Project Setup[/cyan]",
				"",
				fmt.Sprintf("%-15s [green]%s[/green]", "Project", filepath.Base(projectPath)),
				fmt.Sprintf("%-15s [dim]%s[/dim]", "Working Path", cwd),
			}
			if !here {
				setupLines = append(setupLines, fmt.Sprintf("%-15s [dim]%s[/dim]", "Target Path", projectPath))
			}
			console.Print(console.Panel("", setupLines))

			if !ignoreAgentTools {
				if meta := agents.Get(selectedAI); meta != nil && meta.Config.RequiresCLI {
					installURL := meta.Config.InstallURL
					if !util.CheckTool(selectedAI, nil) {
						console.Println()
						console.Print(console.Panel("[red]Agent Detection Error[/red]", []string{
							fmt.Sprintf("[cyan]%s[/cyan] not found", selectedAI),
							fmt.Sprintf("Install from: [cyan]%s[/cyan]", installURL),
							fmt.Sprintf("%s is required to continue with this project type.", meta.Config.Name),
							"",
							"Tip: Use [cyan]--ignore-agent-tools[/cyan] to skip this check",
						}))
						return errExit(1)
					}
				}
			}

			var selectedScript string
			if scriptType != "" {
				if !isValidScriptType(scriptType) {
					console.Print(fmt.Sprintf("[red]Error:[/red] Invalid script type '%s'. Choose from: %s",
						scriptType, strings.Join(scriptTypeKeys(), ", ")))
					return errExit(1)
				}
				selectedScript = scriptType
			} else {
				defaultScript := "sh"
				if runtime.GOOS == "windows" {
					defaultScript = "ps"
				}
				if stdinIsInteractive() {
					choice, err := console.SelectWithArrows(
						scriptChoices(),
						"Choose script type (or press Enter)",
						defaultScript,
					)
					if err != nil {
						return errExit(1)
					}
					selectedScript = choice
				} else {
					selectedScript = defaultScript
				}
			}

			console.Print(fmt.Sprintf("[cyan]Selected coding agent integration:[/cyan] %s", selectedAI))
			console.Print(fmt.Sprintf("[cyan]Selected script type:[/cyan] %s", selectedScript))

			tracker := console.NewStepTracker("Initialize Specify Project")
			tracker.Add("precheck", "Check required tools")
			tracker.Complete("precheck", "ok")
			tracker.Add("ai-select", "Select coding agent integration")
			tracker.Complete("ai-select", selectedAI)
			tracker.Add("script-select", "Select script type")
			tracker.Complete("script-select", selectedScript)
			tracker.Add("integration", "Install integration")
			tracker.Add("shared-infra", "Install shared infrastructure")
			tracker.Add("chmod", "Ensure scripts executable")
			tracker.Add("constitution", "Constitution setup")
			tracker.Add("workflow", "Install bundled workflow")
			tracker.Add("final", "Finalize")

			// integration_parsed_options: always a (possibly empty) map. It is
			// read after the orchestration for the Agent Folder Security notice
			// and the skills-mode determination.
			integrationParsedOptions := map[string]any{}
			parsedOrNil := func() map[string]any {
				if len(integrationParsedOptions) == 0 {
					return nil
				}
				return integrationParsedOptions
			}

			ver := version.Get()

			orchErr := func() error {
				tracker.Start("integration", "")

				mf := manifest.New(resolvedIntegration.Key(), projectPath, ver, true)

				if integrationOptions != "" {
					extra, err := intstate.ParseIntegrationOptions(resolvedIntegration, integrationOptions)
					if err != nil {
						console.Print("[red]Error:[/red] " + err.Error())
						return errExit(1)
					}
					for k, v := range extra {
						integrationParsedOptions[k] = v
					}
				}

				if _, err := resolvedIntegration.Setup(resolvedIntegration, projectPath, mf, integrations.SetupOpts{
					ScriptType: selectedScript,
					Parsed:     parsedOrNil(),
				}); err != nil {
					return err
				}
				if _, err := mf.Save(); err != nil {
					return err
				}

				integrationSettings := intstate.WithIntegrationSetting(
					map[string]any{},
					resolvedIntegration.Key(),
					resolvedIntegration,
					&selectedScript,
					rawOptionsPtr,
					parsedOrNil(),
				)
				key := resolvedIntegration.Key()
				if err := intstate.WriteIntegrationJSON(
					projectPath, ver, &key, []string{key}, integrationSettings,
				); err != nil {
					return err
				}

				integrationName := resolvedIntegration.Meta().Config.Name
				if integrationName == "" {
					integrationName = resolvedIntegration.Key()
				}
				tracker.Complete("integration", integrationName)

				tracker.Start("shared-infra", "")
				if err := installSharedInfraOrExit(
					projectPath, selectedScript, force,
					resolvedIntegration.EffectiveInvokeSeparator(integrationParsedOptions),
				); err != nil {
					return err
				}
				tracker.Complete("shared-infra", fmt.Sprintf("scripts (%s) + templates", selectedScript))

				ensureConstitutionFromTemplate(projectPath, tracker)

				installBundledWorkflow(projectPath, tracker)

				initOpts := map[string]any{
					"ai":                selectedAI,
					"integration":       resolvedIntegration.Key(),
					"here":              here,
					"script":            selectedScript,
					"feature_numbering": "sequential",
					"speckit_version":   ver,
				}
				if isSkillsIntegration(resolvedIntegration, integrationParsedOptions) {
					initOpts["ai_skills"] = true
				}
				if err := initoptions.SaveInitOptions(projectPath, initOpts); err != nil {
					return err
				}

				ensureExecutableScripts(projectPath, tracker)

				if preset != "" {
					if perr := installPresetDuringInit(projectPath, preset); perr != nil {
						printCLIWarning("install", "preset", preset, perr,
							"Continuing without the optional preset.")
					}
				}

				tracker.Complete("final", "project ready")
				return nil
			}()

			if orchErr != nil {
				var ee exitError
				if errors.As(orchErr, &ee) {
					// typer.Exit path: the message was already printed and no
					// cleanup / failure panel is emitted.
					return orchErr
				}
				tracker.Error("final", orchErr.Error())
				console.Print(console.Panel("Failure", []string{"Initialization failed: " + orchErr.Error()}))
				if debug {
					printDebugEnvironment(cwd)
				}
				if !here && pathExists(projectPath) && !dirExistedBefore {
					_ = os.RemoveAll(projectPath)
				}
				return errExit(1)
			}

			console.Print(tracker.Render())
			console.Print("\n[bold green]Project ready.[/bold green]")

			printNextSteps(selectedAI, projectName, here, resolvedIntegration, integrationParsedOptions)
			return nil
		},
	}

	cmd.Flags().StringVar(&scriptType, "script", "", "Script type to use: sh or ps")
	cmd.Flags().BoolVar(&ignoreAgentTools, "ignore-agent-tools", false, "Skip checks for coding agent tools like Claude Code")
	cmd.Flags().BoolVar(&here, "here", false, "Initialize project in the current directory instead of creating a new one")
	cmd.Flags().BoolVar(&force, "force", false, "Force merge/overwrite when using --here (skip confirmation)")
	cmd.Flags().BoolVar(&skipTLS, "skip-tls", false, "Deprecated (no-op). Previously: skip SSL/TLS verification.")
	cmd.Flags().BoolVar(&debug, "debug", false, "Deprecated. Previously: show verbose diagnostic output; currently only prints additional diagnostic details on failure.")
	cmd.Flags().StringVar(&githubToken, "github-token", "", "Deprecated (no-op). Previously: GitHub token for API requests.")
	cmd.Flags().BoolVar(&offline, "offline", false, "Deprecated (no-op). All scaffolding now uses bundled assets.")
	cmd.Flags().StringVar(&preset, "preset", "", "Install a preset during initialization (by preset ID)")
	cmd.Flags().StringVar(&integrationFlag, "integration", "", "AI coding agent integration to use (e.g. --integration copilot). See 'specify check' for available integrations.")
	cmd.Flags().StringVar(&integrationOptions, "integration-options", "", `Options for the integration (e.g. --integration-options="--commands-dir .myagent/cmds")`)

	_ = cmd.Flags().MarkHidden("skip-tls")
	_ = cmd.Flags().MarkHidden("debug")
	_ = cmd.Flags().MarkHidden("github-token")
	_ = cmd.Flags().MarkHidden("offline")

	return cmd
}

// ---------------------------------------------------------------------------
// Selection / validation helpers
// ---------------------------------------------------------------------------

// agentChoices builds the interactive AI selection options in registration
// order (mirrors {key: config["name"] for AGENT_CONFIG.items()}).
func agentChoices() []console.Option {
	metas := agents.Registry()
	out := make([]console.Option, 0, len(metas))
	for i := range metas {
		out = append(out, console.Option{Key: metas[i].Key, Label: metas[i].Config.Name})
	}
	return out
}

// agentConfigKeys returns AGENT_CONFIG keys in registration order (used by the
// invalid-integration error).
func agentConfigKeys() []string {
	metas := agents.Registry()
	out := make([]string, 0, len(metas))
	for i := range metas {
		out = append(out, metas[i].Key)
	}
	return out
}

func scriptChoices() []console.Option {
	out := make([]console.Option, 0, len(agents.ScriptTypeChoices))
	for _, c := range agents.ScriptTypeChoices {
		out = append(out, console.Option{Key: c.Key, Label: c.Label})
	}
	return out
}

func scriptTypeKeys() []string {
	out := make([]string, 0, len(agents.ScriptTypeChoices))
	for _, c := range agents.ScriptTypeChoices {
		out = append(out, c.Key)
	}
	return out
}

func isValidScriptType(s string) bool {
	for _, c := range agents.ScriptTypeChoices {
		if c.Key == s {
			return true
		}
	}
	return false
}

// isSkillsIntegration ports the Python
// `isinstance(resolved_integration, SkillsIntegration) or getattr(resolved_integration, "_skills_mode", False)`.
//
// The registry Format field records the concrete base class, so
// Format == "SkillsIntegration" is exactly the isinstance test. The only class
// carrying a mutable _skills_mode is Copilot, which sets it during setup() to
// copilotTruthy(parsed["skills"]); computing that directly here is equivalent.
func isSkillsIntegration(integ integrations.Integration, parsed map[string]any) bool {
	if integ.Meta().Format == "SkillsIntegration" {
		return true
	}
	if integ.Key() == "copilot" {
		if v, ok := parsed["skills"]; ok {
			return copilotTruthyLike(v)
		}
	}
	return false
}

// copilotTruthyLike mirrors CopilotIntegration's bool(...) coercion of the
// parsed --skills value: nil→false, bool as-is, ""→false, 0→false, else true.
func copilotTruthyLike(v any) bool {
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

// ---------------------------------------------------------------------------
// Orchestration steps
// ---------------------------------------------------------------------------

// ensureConstitutionFromTemplate ports ensure_constitution_from_template: copy
// the constitution template into memory when absent.
func ensureConstitutionFromTemplate(projectPath string, tracker *console.StepTracker) {
	memoryConstitution := filepath.Join(projectPath, ".specify", "memory", "constitution.md")
	templateConstitution := filepath.Join(projectPath, ".specify", "templates", "constitution-template.md")

	if pathExists(memoryConstitution) {
		tracker.Add("constitution", "Constitution setup")
		tracker.Skip("constitution", "existing file preserved")
		return
	}
	if !pathExists(templateConstitution) {
		tracker.Add("constitution", "Constitution setup")
		tracker.Error("constitution", "template not found")
		return
	}

	if err := func() error {
		if err := os.MkdirAll(filepath.Dir(memoryConstitution), 0o777); err != nil {
			return err
		}
		data, err := os.ReadFile(templateConstitution)
		if err != nil {
			return err
		}
		return os.WriteFile(memoryConstitution, data, 0o644)
	}(); err != nil {
		tracker.Add("constitution", "Constitution setup")
		tracker.Error("constitution", err.Error())
		return
	}
	tracker.Add("constitution", "Constitution setup")
	tracker.Complete("constitution", "copied from template")
}

// installBundledWorkflow ports the bundled-workflow install block. All failures
// stay local (tracker.Error) and never propagate to the outer dispatch.
func installBundledWorkflow(projectPath string, tracker *console.StepTracker) {
	if err := func() error {
		bundled := assets.LocateBundledWorkflow("speckit")
		if bundled == "" {
			tracker.Skip("workflow", "bundled workflow not found")
			return nil
		}
		reg := workflows.NewWorkflowRegistry(projectPath)
		if reg.IsInstalled("speckit") {
			tracker.Complete("workflow", "already installed")
			return nil
		}
		destWf := filepath.Join(projectPath, ".specify", "workflows", "speckit")
		if err := os.MkdirAll(destWf, 0o777); err != nil {
			return err
		}
		data, err := fs.ReadFile(assets.CorePack(), "workflows/speckit/workflow.yml")
		if err != nil {
			return err
		}
		destYML := filepath.Join(destWf, "workflow.yml")
		if err := os.WriteFile(destYML, data, 0o644); err != nil {
			return err
		}
		def, err := workflows.WorkflowDefinitionFromYAML(destYML)
		if err != nil {
			return err
		}
		if err := reg.Add("speckit", []workflows.Field{
			{Key: "name", Value: def.Name},
			{Key: "version", Value: def.Version},
			{Key: "description", Value: def.Description},
			{Key: "source", Value: "bundled"},
		}); err != nil {
			return err
		}
		tracker.Complete("workflow", "speckit installed")
		return nil
	}(); err != nil {
		sanitized := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
		tracker.Error("workflow", "install failed: "+truncateRunes(sanitized, 120))
	}
}

// installSharedInfraOrExit ports _install_shared_infra_or_exit: on ValueError /
// OSError it prints the red error line and returns an exit error (typer.Exit).
func installSharedInfraOrExit(projectPath, scriptType string, force bool, invokeSeparator string) error {
	_, err := sharedinfra.InstallSharedInfra(projectPath, scriptType, sharedinfra.InstallOptions{
		Version:         version.Get(),
		Force:           force,
		InvokeSeparator: invokeSeparator,
	})
	if err != nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Failed to install shared infrastructure: %s", err.Error()))
		return errExit(1)
	}
	return nil
}

// ensureExecutableScripts ports __init__.ensure_executable_scripts: add execute
// bits to POSIX .sh scripts (with a "#!" shebang) under .specify/scripts and
// .specify/extensions. No-op on Windows.
func ensureExecutableScripts(projectPath string, tracker *console.StepTracker) {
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
		fi, err := os.Stat(root)
		if err != nil || !fi.IsDir() {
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
	tracker.Add("chmod", "Set script permissions recursively")
	detail := fmt.Sprintf("%d updated", updated)
	if len(failures) > 0 {
		detail += fmt.Sprintf(", %d failed", len(failures))
		tracker.Error("chmod", detail)
	} else {
		tracker.Complete("chmod", detail)
	}
}

// errSkipScript signals that a script was intentionally skipped (symlink, not a
// regular file, unreadable, no shebang, or already executable) rather than
// failing to update.
var errSkipScript = errors.New("skip")

// chmodScript adds the execute bits to a single POSIX shell script, mirroring
// the per-file logic in ensure_executable_scripts. It returns errSkipScript for
// files that should be silently skipped.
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

// printDebugEnvironment ports the hidden --debug diagnostic panel.
func printDebugEnvironment(cwd string) {
	pairs := [][2]string{
		{"Go", runtime.Version()},
		{"Platform", runtime.GOOS},
		{"CWD", cwd},
	}
	labelWidth := 0
	for _, p := range pairs {
		if len(p[0]) > labelWidth {
			labelWidth = len(p[0])
		}
	}
	lines := make([]string, 0, len(pairs))
	for _, p := range pairs {
		lines = append(lines, fmt.Sprintf("%-*s → [bright_black]%s[/bright_black]", labelWidth, p[0], p[1]))
	}
	console.Print(console.Panel("Debug Environment", lines))
}

// ---------------------------------------------------------------------------
// Next-steps output (init.py ~619-785)
// ---------------------------------------------------------------------------

func printNextSteps(selectedAI, projectName string, here bool, resolvedIntegration integrations.Integration, parsed map[string]any) {
	meta := agents.Get(selectedAI)
	if meta != nil {
		agentFolder := meta.Config.Folder
		if agentFolder == "" {
			if v, ok := parsed["commands_dir"].(string); ok {
				agentFolder = v
			}
		}
		if agentFolder != "" {
			console.Println()
			console.Print(console.Panel("[yellow]Agent Folder Security[/yellow]", []string{
				"Some agents may store credentials, auth tokens, or other identifying and private artifacts in the agent folder within your project.",
				fmt.Sprintf("Consider adding [cyan]%s[/cyan] (or parts of it) to [cyan].gitignore[/cyan] to prevent accidental credential leakage.", agentFolder),
			}))
		}
	}

	var steps []string
	stepNum := 2
	if !here {
		steps = append(steps, fmt.Sprintf("1. Go to the project folder: [cyan]cd %s[/cyan]", projectName))
	} else {
		steps = append(steps, "1. You're already in the project directory!")
	}

	isSkills := isSkillsIntegration(resolvedIntegration, parsed)

	codexSkillMode := selectedAI == "codex" && isSkills
	zcodeSkillMode := selectedAI == "zcode" && isSkills
	claudeSkillMode := selectedAI == "claude" && isSkills
	kimiSkillMode := selectedAI == "kimi"
	agySkillMode := selectedAI == "agy" && isSkills
	traeSkillMode := selectedAI == "trae"
	cursorAgentSkillMode := selectedAI == "cursor-agent" && isSkills
	copilotSkillMode := selectedAI == "copilot" && isSkills
	devinSkillMode := selectedAI == "devin"
	zedSkillMode := selectedAI == "zed" && isSkills
	clineSkillMode := selectedAI == "cline"
	nativeSkillMode := codexSkillMode || zcodeSkillMode || claudeSkillMode || kimiSkillMode ||
		agySkillMode || traeSkillMode || cursorAgentSkillMode || copilotSkillMode ||
		devinSkillMode || zedSkillMode

	if codexSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start Codex in this project directory; spec-kit skills were installed to [cyan].agents/skills[/cyan]", stepNum))
		stepNum++
	}
	if zcodeSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start ZCode in this project directory; spec-kit skills were installed to [cyan].zcode/skills[/cyan]", stepNum))
		stepNum++
	}
	if claudeSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start Claude in this project directory; spec-kit skills were installed to [cyan].claude/skills[/cyan]", stepNum))
		stepNum++
	}
	if cursorAgentSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start Cursor Agent in this project directory; spec-kit skills were installed to [cyan].cursor/skills[/cyan]", stepNum))
		stepNum++
	}
	if devinSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start Devin in this project directory; spec-kit skills were installed to [cyan].devin/skills[/cyan]", stepNum))
		stepNum++
	}
	if zedSkillMode {
		steps = append(steps, fmt.Sprintf("%d. Start Zed in this project directory; spec-kit skills were installed to [cyan].agents/skills[/cyan]", stepNum))
		stepNum++
	}

	usageLabel := "slash commands"
	if nativeSkillMode {
		usageLabel = "skills"
	}

	aiSkillsEnabled := isSkills
	displayCmd := func(name string) string {
		if agents.IsDollarSkillsAgent(selectedAI, aiSkillsEnabled) {
			return "$speckit-" + name
		}
		if kimiSkillMode {
			return "/skill:speckit-" + name
		}
		if agents.IsSlashSkillsAgent(selectedAI, aiSkillsEnabled) || clineSkillMode {
			return "/speckit-" + name
		}
		return "/speckit." + name
	}

	steps = append(steps, fmt.Sprintf("%d. Start using %s with your coding agent:", stepNum, usageLabel))
	steps = append(steps, fmt.Sprintf("   %d.1 [cyan]%s[/] - Establish project principles", stepNum, displayCmd("constitution")))
	steps = append(steps, fmt.Sprintf("   %d.2 [cyan]%s[/] - Create baseline specification", stepNum, displayCmd("specify")))
	steps = append(steps, fmt.Sprintf("   %d.3 [cyan]%s[/] - Create implementation plan", stepNum, displayCmd("plan")))
	steps = append(steps, fmt.Sprintf("   %d.4 [cyan]%s[/] - Generate actionable tasks", stepNum, displayCmd("tasks")))
	steps = append(steps, fmt.Sprintf("   %d.5 [cyan]%s[/] - Execute implementation", stepNum, displayCmd("implement")))
	steps = append(steps, fmt.Sprintf("   %d.6 [cyan]%s[/] - Assess the codebase and append remaining work as tasks", stepNum, displayCmd("converge")))

	console.Println()
	console.Print(console.Panel("Next Steps", steps))

	enhancementIntro := "Optional commands that you can use for your specs [bright_black](improve quality & confidence)[/bright_black]"
	if nativeSkillMode {
		enhancementIntro = "Optional skills that you can use for your specs [bright_black](improve quality & confidence)[/bright_black]"
	}
	enhancementLines := []string{
		enhancementIntro,
		"",
		fmt.Sprintf("○ [cyan]%s[/] [bright_black](optional)[/bright_black] - Ask structured questions to de-risk ambiguous areas before planning (run before [cyan]%s[/] if used)", displayCmd("clarify"), displayCmd("plan")),
		fmt.Sprintf("○ [cyan]%s[/] [bright_black](optional)[/bright_black] - Cross-artifact consistency & alignment report (after [cyan]%s[/], before [cyan]%s[/])", displayCmd("analyze"), displayCmd("tasks"), displayCmd("implement")),
		fmt.Sprintf("○ [cyan]%s[/] [bright_black](optional)[/bright_black] - Generate quality checklists to validate requirements completeness, clarity, and consistency (after [cyan]%s[/])", displayCmd("checklist"), displayCmd("plan")),
	}
	enhancementsTitle := "Enhancement Commands"
	if nativeSkillMode {
		enhancementsTitle = "Enhancement Skills"
	}
	console.Println()
	console.Print(console.Panel(enhancementsTitle, enhancementLines))
}

// ---------------------------------------------------------------------------
// small local helpers
// ---------------------------------------------------------------------------

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// resolveAbs mirrors pathlib.Path(p).resolve(strict=False): make absolute, then
// resolve symlinks for the longest existing prefix (leaving non-existent
// trailing components lexically normalized). This matches the resolved
// project_root the integration manifest stores, so Setup's root-consistency
// check passes even when the working directory sits under a symlink (e.g.
// /var -> /private/var on macOS).
func resolveAbs(p string) string {
	if !filepath.IsAbs(p) {
		if wd, err := os.Getwd(); err == nil {
			p = filepath.Join(wd, p)
		} else {
			p = filepath.Clean(p)
		}
	}
	var rem []string
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			full := resolved
			for i := len(rem) - 1; i >= 0; i-- {
				full = filepath.Join(full, rem[i])
			}
			return full
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		rem = append(rem, filepath.Base(cur))
		cur = parent
	}
}

// installPresetDuringInit ports the `if preset:` block of commands/init.py. It
// installs a preset from a local directory, a bundled (embedded) preset, or the
// preset catalog, printing the same warnings as Python for the "not in catalog"
// and "bundled but missing" cases (which return nil so no generic warning is
// added). Any other failure is returned so the caller emits the single
// _print_cli_warning("install", "preset", ...) diagnostic, exactly matching the
// Python inner/outer PresetError/Exception handlers (both of which format an
// identical warning line).
func installPresetDuringInit(projectPath, preset string) error {
	presetManager := presets.NewPresetManager(projectPath)
	speckitVer := version.Get()

	localPath := resolveAbs(preset)
	if isDir(localPath) && pathExists(filepath.Join(localPath, "preset.yml")) {
		_, err := presetManager.InstallFromDirectory(localPath, speckitVer, 10)
		return err
	}

	bundledPath := assets.LocateBundledPreset(preset)
	if bundledPath != "" {
		tmp, err := os.MkdirTemp("", "speckit-bundled-preset-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err := materializeBundledPreset(bundledPath, tmp); err != nil {
			return err
		}
		_, err = presetManager.InstallFromDirectory(tmp, speckitVer, 10)
		return err
	}

	presetCatalog := presets.NewPresetCatalog(projectPath)
	packInfo := presetCatalog.GetPackInfo(preset)
	if packInfo == nil {
		console.Print(fmt.Sprintf(
			"[yellow]Warning:[/yellow] Preset '%s' not found in catalog. Skipping.", preset))
		return nil
	}
	if truthy(packInfo["bundled"]) && !truthy(packInfo["download_url"]) {
		console.Print(fmt.Sprintf(
			"[yellow]Warning:[/yellow] Preset '%s' is bundled with spec-kit "+
				"but could not be found in the installed package.", preset))
		console.Print("This usually means the spec-kit installation is incomplete or corrupted.")
		console.Print("Try reinstalling: " + extensions.REINSTALL_COMMAND)
		return nil
	}

	zipPath, err := presetCatalog.DownloadPack(preset, "")
	if err != nil {
		return err
	}
	defer func() {
		if pathExists(zipPath) {
			_ = os.Remove(zipPath)
		}
	}()
	_, err = presetManager.InstallFromZip(zipPath, speckitVer, 10)
	return err
}

// materializeBundledPreset copies the embedded core_pack subtree rooted at
// embeddedRoot (e.g. "presets/<id>") into destDir so InstallFromDirectory (an OS
// filesystem operation) can read it. Python's _locate_bundled_preset returns a
// real on-disk path inside the installed wheel; the Go build ships bundled
// presets in the embedded assets, so they are materialized to a temp directory
// first. Behaviour and output are identical.
func materializeBundledPreset(embeddedRoot, destDir string) error {
	fsys := assets.CorePack()
	return fs.WalkDir(fsys, embeddedRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := "."
		if p != embeddedRoot {
			rel = strings.TrimPrefix(p, embeddedRoot+"/")
		}
		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

// resolveActiveSkillsDir ports specify_cli.resolve_active_skills_dir: return the
// active skills directory (creating it on demand when ai_skills is enabled), or
// ("", false, nil) when skills are not active. It is wired into the
// registrar/extensions ResolveActiveSkillsDir deferred hooks so preset and
// extension installs register agent skills.
//
// Deviation: the safe-directory containment check reuses
// sharedinfra.EnsureSafeSharedDirectory, which formats its (rare, symlink-attack
// only) errors with the default "Shared infrastructure directory" context rather
// than Python's "agent skills directory". For the Kimi native-skills fallback
// (ai_skills not boolean True) the directory must already exist, so passing
// through the create=True entry point performs the same validation without
// creating anything.
func resolveActiveSkillsDir(projectRoot string) (string, bool, error) {
	opts := initoptions.LoadInitOptions(projectRoot)

	agent, ok := opts["ai"].(string)
	if !ok || agent == "" {
		return "", false, nil
	}

	aiSkillsEnabled := initoptions.IsAISkillsEnabled(opts)
	if !aiSkillsEnabled && agent != "kimi" {
		return "", false, nil
	}

	skillsDir := filepath.Join(projectRoot, filepath.FromSlash(agents.SkillsDir(agent)))

	if !aiSkillsEnabled {
		// Kimi native-skills fallback when ai_skills is not boolean True: use the
		// native skills directory only if it already exists.
		if !isDir(skillsDir) {
			return "", false, nil
		}
		if err := sharedinfra.EnsureSafeSharedDirectory(projectRoot, skillsDir); err != nil {
			return "", false, err
		}
		return skillsDir, true, nil
	}

	// ai_skills is boolean True: create the directory safely.
	if err := sharedinfra.EnsureSafeSharedDirectory(projectRoot, skillsDir); err != nil {
		return "", false, err
	}
	return skillsDir, true, nil
}

// isDir reports whether p is an existing directory (mirrors Path.is_dir()).
func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// truthy mirrors Python truthiness for the JSON scalar values catalog pack-info
// maps carry (nil/false/""/0/empty-collections are falsey).
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

// cliErrorDetail ports _cli_error_detail: a compact one-line exception detail.
func cliErrorDetail(err error) string {
	detail := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if detail != "" {
		return detail
	}
	return fmt.Sprintf("%T", err)
}

// cliPhaseLabel ports _cli_phase_label: a stable operation label for user-facing
// diagnostics.
func cliPhaseLabel(phase, targetKind, target string) string {
	label := strings.TrimSpace(phase + " " + targetKind)
	if target != "" {
		label = fmt.Sprintf("%s '%s'", label, target)
	}
	return label
}

// printCLIWarning ports _print_cli_warning: name the failed CLI phase and target.
func printCLIWarning(phase, targetKind, target string, err error, continuing string) {
	label := cliPhaseLabel(phase, targetKind, target)
	console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] Failed to %s: %s", label, cliErrorDetail(err)))
	if continuing != "" {
		console.Print(fmt.Sprintf("[dim]%s[/dim]", continuing))
	}
}

// truncateRunes returns the first n runes of s (mirrors Python's s[:n] slicing
// over a str, which is codepoint-based).
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
