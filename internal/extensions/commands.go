// Extension command group — the `specify extension ...` (and nested
// `specify extension catalog ...`) CLI surface.
//
// Faithful Go port of src/specify_cli/extensions/_commands.py. The Python module
// builds a Typer group (extension) with a nested group (extension catalog). This
// file mirrors that tree with cobra, matching every subcommand, flag, help
// string, and user-visible output line.
//
// Deviations (see the StructuredOutput notes on this task):
//   - The `update` rollback restores command files by re-registering from the
//     restored extension directory (RegisterCommandsForAllAgents) instead of
//     physically backing up per-agent command files, because the registrar's
//     per-agent path helpers (AGENT_CONFIGS / _resolve_agent_dir /
//     _compute_output_name) are unexported. The on-disk result is equivalent and
//     the emitted stdout is unchanged.
//   - The ambiguous display-name error uses a plain aligned listing instead of a
//     rich.Table (the console package has no Table renderer).
//   - Catalog-config writes use yaml.v3, which indents block-sequence items under
//     their key (the documented yaml.v3-vs-PyYAML whitespace divergence used
//     elsewhere in this repo).
//   - `update` compares/prints raw version strings rather than the
//     packaging-normalized forms, and uses a ">"-specifier comparison instead of
//     a raw Version comparison (differs only for pre/post/local versions).
//   - typer.confirm is mirrored by promptConfirm ([y/N], default False, empty/EOF
//     → False).
package extensions

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/pyyaml"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Exit handling (mirrors typer.Exit; main dispatches on the Code() int method).
// ---------------------------------------------------------------------------

type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCode) Code() int     { return e.code }

// exit returns a non-nil exit error for code, mirroring `raise typer.Exit(code)`.
func exit(code int) error { return exitCode{code: code} }

// isExit reports whether err is an already-handled exit sentinel.
func isExit(err error) bool {
	var e exitCode
	return errors.As(err, &e)
}

// ---------------------------------------------------------------------------
// Console helpers
// ---------------------------------------------------------------------------

// printErr writes a red "Error:" line, the ubiquitous
// console.print("[red]Error:[/red] ...") idiom.
func printErr(msg string) { console.Print("[red]Error:[/red] " + msg) }

// promptConfirm mirrors typer.confirm(question) with default False: it prints
// "<question> [y/N]: " and treats "y"/"yes" (case-insensitive) as True and
// everything else (including an empty/EOF response) as False.
func promptConfirm(question string) bool {
	fmt.Fprintf(os.Stdout, "%s [y/N]: ", question)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

var markupEscapeRe = regexp.MustCompile(`(\\*)(\[[a-z#/@][^\[]*?])`)

// escapeMarkup mirrors rich.markup.escape: it backslash-escapes text that would
// otherwise be interpreted as console markup, preventing markup injection when a
// user-supplied id/repr is interpolated into a styled message.
func escapeMarkup(markup string) string {
	markup = markupEscapeRe.ReplaceAllStringFunc(markup, func(m string) string {
		sub := markupEscapeRe.FindStringSubmatch(m)
		backslashes, text := sub[1], sub[2]
		return backslashes + backslashes + "\\" + text
	})
	if strings.HasSuffix(markup, "\\") && !strings.HasSuffix(markup, "\\\\") {
		return markup + "\\"
	}
	return markup
}

// expandUser expands a leading ~ to the user's home directory, mirroring
// Path(...).expanduser() for the common ~ / ~/... cases.
func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// thousands formats an integer value with comma grouping, mirroring Python's
// f"{x:,}". Non-integer values fall back to str(v).
func thousands(v any) string {
	n, ok := pyInt(v)
	if !ok {
		return pyStr(v)
	}
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// tagsJoin joins a list value's elements with ", " via str() on each element,
// mirroring ", ".join(str(t) for t in value).
func tagsJoin(v any) string {
	list, _ := v.([]any)
	parts := make([]string, len(list))
	for i, t := range list {
		parts[i] = pyStr(t)
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// require_specify_project shim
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

// ---------------------------------------------------------------------------
// _resolve_installed_extension
// ---------------------------------------------------------------------------

// resolveInstalledExtension resolves an extension argument (ID or display name)
// to an installed extension. Ports _resolve_installed_extension.
//
// Returns ("", "", nil) when allowNotFound is true and no match exists;
// otherwise a non-nil error (already printed) signals the caller to return it.
func resolveInstalledExtension(argument string, installed []map[string]any, commandName string, allowNotFound bool) (string, string, error) {
	// First, try exact ID match.
	for _, ext := range installed {
		if pyStr(ext["id"]) == argument {
			return pyStr(ext["id"]), pyStr(ext["name"]), nil
		}
	}

	// If not found by ID, try display-name match.
	var nameMatches []map[string]any
	for _, ext := range installed {
		if strings.ToLower(pyStr(ext["name"])) == strings.ToLower(argument) {
			nameMatches = append(nameMatches, ext)
		}
	}

	if len(nameMatches) == 1 {
		return pyStr(nameMatches[0]["id"]), pyStr(nameMatches[0]["name"]), nil
	} else if len(nameMatches) > 1 {
		console.Print(fmt.Sprintf(
			"[red]Error:[/red] Extension name '%s' is ambiguous. "+
				"Multiple installed extensions share this name:", escapeMarkup(argument)))
		printAmbiguousTable(nameMatches, false)
		console.Print("\nPlease rerun using the extension ID:")
		console.Print(fmt.Sprintf("  [bold]specify extension %s <extension-id>[/bold]", commandName))
		return "", "", exit(1)
	}

	if allowNotFound {
		return "", "", nil
	}
	printErr(fmt.Sprintf("Extension '%s' is not installed", escapeMarkup(argument)))
	return "", "", exit(1)
}

// printAmbiguousTable prints the "Matching extensions" listing for an ambiguous
// display-name match. It approximates the rich.Table used by Python (the console
// package has no Table renderer): a titled, aligned ID/Name/Version[/Catalog]
// listing. withCatalog adds the source-catalog column (catalog lookups).
func printAmbiguousTable(matches []map[string]any, withCatalog bool) {
	console.Print("Matching extensions")
	for _, ext := range matches {
		line := fmt.Sprintf("  %s  %s  %s",
			escapeMarkup(pyStr(getOr(ext, "id", ""))),
			escapeMarkup(pyStr(getOr(ext, "name", ""))),
			escapeMarkup(pyStr(getOr(ext, "version", ""))))
		if withCatalog {
			line += "  " + escapeMarkup(pyStr(getOr(ext, "_catalog_name", "")))
		}
		console.Print(line)
	}
}

// ---------------------------------------------------------------------------
// _resolve_catalog_extension
// ---------------------------------------------------------------------------

// resolveCatalogExtension resolves an extension argument (ID or display name)
// from the catalog. Ports _resolve_catalog_extension.
//
// Returns (extInfo, catalogErr, exitErr):
//   - found:         (info, nil, nil)
//   - catalog error: (nil, err, nil)
//   - ambiguous:     (nil, nil, exit(1)) after printing the table
//   - not found:     (nil, nil, nil)
func resolveCatalogExtension(argument string, catalog *ExtensionCatalog, commandName string) (map[string]any, error, error) {
	// First try by ID.
	extInfo, err := catalog.GetExtensionInfo(argument)
	if err != nil {
		return nil, err, nil
	}
	if extInfo != nil {
		return extInfo, nil, nil
	}

	// Try by display name — search using argument as query, then filter for an
	// exact (case-insensitive) name match.
	searchResults, err := catalog.Search(argument, "", "", false)
	if err != nil {
		return nil, err, nil
	}
	var nameMatches []map[string]any
	for _, ext := range searchResults {
		if strings.ToLower(pyStr(ext["name"])) == strings.ToLower(argument) {
			nameMatches = append(nameMatches, ext)
		}
	}

	if len(nameMatches) == 1 {
		return nameMatches[0], nil, nil
	} else if len(nameMatches) > 1 {
		console.Print(fmt.Sprintf(
			"[red]Error:[/red] Extension name '%s' is ambiguous. "+
				"Multiple catalog extensions share this name:", escapeMarkup(argument)))
		printAmbiguousTable(nameMatches, true)
		console.Print("\nPlease rerun using the extension ID:")
		console.Print(fmt.Sprintf("  [bold]specify extension %s <extension-id>[/bold]", commandName))
		return nil, nil, exit(1)
	}

	return nil, nil, nil
}

// ---------------------------------------------------------------------------
// extension list
// ---------------------------------------------------------------------------

func extensionList(available, allExtensions bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewExtensionManager(projectRoot)
	installed := manager.ListInstalled()

	if len(installed) == 0 && !(available || allExtensions) {
		console.Print("[yellow]No extensions installed.[/yellow]")
		console.Print("\nInstall an extension with:")
		console.Print("  specify extension add <extension-name>")
		return nil
	}

	if len(installed) > 0 {
		console.Print("\n[bold cyan]Installed Extensions:[/bold cyan]\n")
		for _, ext := range installed {
			enabled := pyBool(ext["enabled"])
			statusIcon := "✓"
			statusColor := "green"
			if !enabled {
				statusIcon = "✗"
				statusColor = "red"
			}
			status := "Disabled"
			if enabled {
				status = "Enabled"
			}
			console.Print(fmt.Sprintf("  [%s]%s[/%s] [bold]%s[/bold] (v%s)",
				statusColor, statusIcon, statusColor,
				escapeMarkup(pyStr(ext["name"])), escapeMarkup(pyStr(ext["version"]))))
			console.Print(fmt.Sprintf("     [dim]%s[/dim]", escapeMarkup(pyStr(ext["id"]))))
			console.Print(fmt.Sprintf("     %s", escapeMarkup(pyStr(ext["description"]))))
			console.Print(fmt.Sprintf("     Commands: %s | Hooks: %s | Priority: %s | Status: %s",
				pyStr(ext["command_count"]), pyStr(ext["hook_count"]), pyStr(ext["priority"]), status))
			console.Println()
		}
	}

	if available || allExtensions {
		console.Print("\nInstall an extension:")
		console.Print("  [cyan]specify extension add <name>[/cyan]")
	}
	return nil
}

// ---------------------------------------------------------------------------
// catalog list
// ---------------------------------------------------------------------------

func catalogList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewExtensionCatalog(projectRoot)

	activeCatalogs, err := catalog.GetActiveCatalogs()
	if err != nil {
		printErr(escapeMarkup(err.Error()))
		return exit(1)
	}

	console.Print("\n[bold cyan]Active Extension Catalogs:[/bold cyan]\n")
	for _, entry := range activeCatalogs {
		installStr := "[yellow]discovery only[/yellow]"
		if entry.InstallAllowed {
			installStr = "[green]install allowed[/green]"
		}
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (priority %d)", escapeMarkup(entry.Name), entry.Priority))
		if entry.Description != "" {
			console.Print(fmt.Sprintf("     %s", escapeMarkup(entry.Description)))
		}
		console.Print(fmt.Sprintf("     URL: %s", escapeMarkup(entry.URL)))
		console.Print(fmt.Sprintf("     Install: %s", installStr))
		console.Println()
	}

	configPath := filepath.Join(projectRoot, ".specify", "extension-catalogs.yml")
	home, _ := os.UserHomeDir()
	userConfigPath := filepath.Join(home, ".specify", "extension-catalogs.yml")
	if os.Getenv("SPECKIT_CATALOG_URL") != "" {
		console.Print("[dim]Catalog configured via SPECKIT_CATALOG_URL environment variable.[/dim]")
	} else {
		projLoaded := false
		if pathExists(configPath) {
			cats, cerr := catalog.LoadCatalogConfig(configPath)
			projLoaded = cerr == nil && cats != nil
		}
		if projLoaded {
			label := escapeMarkup(util.DisplayProjectPath(projectRoot, configPath))
			console.Print(fmt.Sprintf("[dim]Config: %s[/dim]", label))
		} else {
			userLoaded := false
			if pathExists(userConfigPath) {
				cats, cerr := catalog.LoadCatalogConfig(userConfigPath)
				userLoaded = cerr == nil && cats != nil
			}
			if userLoaded {
				console.Print("[dim]Config: ~/.specify/extension-catalogs.yml[/dim]")
			} else {
				console.Print("[dim]Using built-in default catalog stack.[/dim]")
				console.Print("[dim]Add .specify/extension-catalogs.yml to customize.[/dim]")
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// catalog add / remove config helpers
// ---------------------------------------------------------------------------

// loadCatalogCommandConfig loads an extension catalog CLI config with the same
// user-facing shape errors as _load_catalog_command_config. On a read/parse
// error or non-mapping root it prints the error and returns exit(1). A None
// document yields an empty ordered mapping.
func loadCatalogCommandConfig(projectRoot, configPath string) (*registrar.OrderedMap, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		label := escapeMarkup(util.DisplayProjectPath(projectRoot, configPath))
		console.Print(fmt.Sprintf("[red]Error:[/red] Failed to read %s: %s", label, escapeMarkup(err.Error())))
		return nil, exit(1)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		label := escapeMarkup(util.DisplayProjectPath(projectRoot, configPath))
		console.Print(fmt.Sprintf("[red]Error:[/red] Failed to read %s: %s", label, escapeMarkup(err.Error())))
		return nil, exit(1)
	}
	if len(doc.Content) == 0 {
		return registrar.NewOrderedMap(), nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && (root.Tag == "!!null" || root.Value == "") {
		return registrar.NewOrderedMap(), nil
	}
	if root.Kind != yaml.MappingNode {
		label := escapeMarkup(util.DisplayProjectPath(projectRoot, configPath))
		console.Print(fmt.Sprintf(
			"[red]Error:[/red] Invalid catalog config %s: expected a YAML mapping at the root.", label))
		return nil, exit(1)
	}
	om, _ := nodeToOrdered(root).(*registrar.OrderedMap)
	if om == nil {
		om = registrar.NewOrderedMap()
	}
	return om, nil
}

// nodeToOrdered converts a decoded yaml.Node tree into order-preserving Go
// containers (*registrar.OrderedMap / []any) and typed scalars.
func nodeToOrdered(node *yaml.Node) any {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil
		}
		return nodeToOrdered(node.Content[0])
	case yaml.MappingNode:
		om := registrar.NewOrderedMap()
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			om.Set(key, nodeToOrdered(node.Content[i+1]))
		}
		return om
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			out = append(out, nodeToOrdered(child))
		}
		return out
	default:
		var v any
		if err := node.Decode(&v); err != nil {
			return node.Value
		}
		return v
	}
}

// dumpCatalogConfig serializes a catalog config mapping, mirroring
// yaml.safe_dump(config, default_flow_style=False, sort_keys=False,
// allow_unicode=True). The order-preserving OrderedMap keeps key order; yaml.v3
// indents block-sequence items under their key (documented divergence).
func dumpCatalogConfig(config *registrar.OrderedMap) string {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(config); err != nil {
		_ = enc.Close()
		return ""
	}
	_ = enc.Close()
	return buf.String()
}

func catalogAdd(urlArg, name string, priority int, installAllowed bool, description string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	specifyDir := filepath.Join(projectRoot, ".specify")

	// Validate URL.
	tmpCatalog := NewExtensionCatalog(projectRoot)
	if verr := tmpCatalog.ValidateCatalogURL(urlArg); verr != nil {
		printErr(escapeMarkup(verr.Error()))
		return exit(1)
	}

	configPath := filepath.Join(specifyDir, "extension-catalogs.yml")

	var config *registrar.OrderedMap
	if pathExists(configPath) {
		config, err = loadCatalogCommandConfig(projectRoot, configPath)
		if err != nil {
			return err
		}
	} else {
		config = registrar.NewOrderedMap()
	}

	catalogsRaw := config.GetOr("catalogs", []any{})
	catalogs, ok := catalogsRaw.([]any)
	if !ok {
		printErr("Invalid catalog config: 'catalogs' must be a list.")
		return exit(1)
	}

	safeName := escapeMarkup(name)
	safeURL := escapeMarkup(urlArg)

	// Check for duplicate name.
	for _, existing := range catalogs {
		if em, ok := existing.(*registrar.OrderedMap); ok {
			if s, ok := em.GetOr("name", nil).(string); ok && s == name {
				console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] A catalog named '%s' already exists.", safeName))
				console.Print("Use 'specify extension catalog remove' first, or choose a different name.")
				return exit(1)
			}
		}
	}

	newEntry := registrar.NewOrderedMap()
	newEntry.Set("name", name)
	newEntry.Set("url", urlArg)
	newEntry.Set("priority", priority)
	newEntry.Set("install_allowed", installAllowed)
	newEntry.Set("description", description)
	catalogs = append(catalogs, newEntry)

	config.Set("catalogs", catalogs)
	if werr := os.WriteFile(configPath, []byte(dumpCatalogConfig(config)), 0o644); werr != nil {
		return werr
	}

	installLabel := "discovery only"
	if installAllowed {
		installLabel = "install allowed"
	}
	console.Print(fmt.Sprintf("\n[green]✓[/green] Added catalog '[bold]%s[/bold]' (%s)", safeName, installLabel))
	console.Print(fmt.Sprintf("  URL: %s", safeURL))
	console.Print(fmt.Sprintf("  Priority: %d", priority))
	label := escapeMarkup(util.DisplayProjectPath(projectRoot, configPath))
	console.Print(fmt.Sprintf("\nConfig saved to %s", label))
	return nil
}

func catalogRemove(name string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	specifyDir := filepath.Join(projectRoot, ".specify")

	configPath := filepath.Join(specifyDir, "extension-catalogs.yml")
	if !pathExists(configPath) {
		printErr("No catalog config found. Nothing to remove.")
		return exit(1)
	}

	config, err := loadCatalogCommandConfig(projectRoot, configPath)
	if err != nil {
		return err
	}

	catalogsRaw := config.GetOr("catalogs", []any{})
	catalogs, ok := catalogsRaw.([]any)
	if !ok {
		printErr("Invalid catalog config: 'catalogs' must be a list.")
		return exit(1)
	}
	safeName := escapeMarkup(name)
	originalCount := len(catalogs)

	kept := []any{}
	for _, c := range catalogs {
		em, ok := c.(*registrar.OrderedMap)
		if !ok {
			continue
		}
		if s, ok := em.GetOr("name", nil).(string); ok && s == name {
			continue
		}
		kept = append(kept, c)
	}

	if len(kept) == originalCount {
		printErr(fmt.Sprintf("Catalog '%s' not found.", safeName))
		return exit(1)
	}

	config.Set("catalogs", kept)
	if werr := os.WriteFile(configPath, []byte(dumpCatalogConfig(config)), 0o644); werr != nil {
		return werr
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Removed catalog '%s'", safeName))
	if len(kept) == 0 {
		console.Print("\n[dim]No catalogs remain in config. Built-in defaults will be used.[/dim]")
	}
	return nil
}

// ---------------------------------------------------------------------------
// extension add
// ---------------------------------------------------------------------------

func extensionAdd(extension string, dev bool, fromURL string, force bool, priority int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	// Validate priority.
	if priority < 1 {
		printErr("Priority must be a positive integer (1 or higher)")
		return exit(1)
	}

	manager := NewExtensionManager(projectRoot)
	speckitVersion := version.Get()

	if force {
		console.Print("[yellow]--force:[/yellow] Will overwrite if already installed")
	}

	// Prompt for URL-based installs BEFORE the (dropped) status spinner so the
	// user can respond to the confirmation. Guard with `not dev` so --dev + --from
	// does not show a confusing confirmation for a URL that will be ignored.
	if fromURL != "" && !dev {
		parsed, _ := url.Parse(fromURL)
		host := ""
		scheme := ""
		if parsed != nil {
			host = strings.ToLower(parsed.Hostname())
			scheme = parsed.Scheme
		}
		isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
		if scheme != "https" && !(scheme == "http" && isLocalhost) {
			printErr("URL must use HTTPS for security.")
			console.Print("HTTP is only allowed for localhost URLs.")
			return exit(1)
		}

		safeURL := escapeMarkup(fromURL)
		console.Println()
		console.Print(console.Panel("[bold yellow]⚠ Untrusted Source[/bold yellow]", []string{
			"[bold]You are installing an extension from an external URL that is not",
			"listed in any of your configured extension catalogs.[/bold]",
			"",
			"URL: " + safeURL,
			"",
			"Only install extensions from sources you trust.",
		}))
		console.Println()
		if !promptConfirm("Continue with installation?") {
			console.Print("Cancelled")
			return exit(0)
		}
	}

	manifest, err := doExtensionAdd(manager, projectRoot, extension, dev, fromURL, force, priority, speckitVersion)
	if err != nil {
		if isExit(err) {
			return err
		}
		return printInstallError(err)
	}

	console.Print("\n[green]✓[/green] Extension installed successfully!")
	console.Print(fmt.Sprintf("\n[bold]%s[/bold] (v%s)", escapeMarkup(manifest.Name()), escapeMarkup(manifest.Version())))
	console.Print(fmt.Sprintf("  %s", escapeMarkup(manifest.Description())))

	for _, warning := range manifest.Warnings {
		console.Print(fmt.Sprintf("\n[yellow]⚠  Compatibility warning:[/yellow] %s", escapeMarkup(warning)))
	}

	isCline := pyStr(getOr(initoptions.LoadInitOptions(projectRoot), "ai", nil)) == "cline"

	console.Print("\n[bold cyan]Provided commands:[/bold cyan]")
	for _, cmd := range manifest.Commands() {
		cmdName := pyStr(cmd["name"])
		if isCline {
			cmdName = formatClineCommandName(cmdName)
		}
		console.Print(fmt.Sprintf("  • %s - %s", escapeMarkup(cmdName), escapeMarkup(pyStr(getOr(cmd, "description", "")))))
	}

	// Report agent skills registration.
	regMeta := manager.Registry().Get(manifest.ID())
	var regSkills []string
	if regMeta != nil {
		regSkills = validNameList(regMeta.GetOr("registered_skills", nil))
	}
	if len(regSkills) > 0 {
		console.Print(fmt.Sprintf("\n[green]✓[/green] %d agent skill(s) auto-registered", len(regSkills)))
	}

	console.Print("\n[yellow]⚠[/yellow]  Configuration may be required")
	console.Print(fmt.Sprintf("   Check: .specify/extensions/%s/", escapeMarkup(manifest.ID())))
	return nil
}

// doExtensionAdd runs the install branches, returning the installed manifest or
// an error. Already-printed exit errors propagate; Extension/Validation/Compat
// errors are classified by the caller.
func doExtensionAdd(manager *ExtensionManager, projectRoot, extension string, dev bool, fromURL string, force bool, priority int, speckitVersion string) (*ExtensionManifest, error) {
	safeExtension := escapeMarkup(extension)

	installBundled := func(bundledPath string) (*ExtensionManifest, error) {
		tmp, err := materializeBundledExtension(bundledPath)
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		// Bundled path omits link_commands (default False), matching the Python
		// install_from_directory(bundled_path, speckit_version, priority=..., force=...).
		return manager.InstallFromDirectory(tmp, speckitVersion, true, priority, false, force)
	}

	if dev {
		// Install from local directory.
		sourcePath := resolvePath(expandUser(extension))
		safeSourcePath := escapeMarkup(sourcePath)
		if !pathExists(sourcePath) {
			printErr(fmt.Sprintf("Directory not found: %s", safeSourcePath))
			return nil, exit(1)
		}
		if !pathExists(filepath.Join(sourcePath, "extension.yml")) {
			printErr(fmt.Sprintf("No extension.yml found in %s", safeSourcePath))
			return nil, exit(1)
		}
		if force {
			console.Print(fmt.Sprintf("[yellow]--force:[/yellow] Installing from [cyan]%s[/cyan] (will overwrite if already installed)...", safeSourcePath))
		}
		return manager.InstallFromDirectory(sourcePath, speckitVersion, true, priority, true, force)
	}

	if fromURL != "" {
		safeURL := escapeMarkup(fromURL)
		console.Print(fmt.Sprintf("Downloading from %s...", safeURL))

		downloadDir := filepath.Join(projectRoot, ".specify", "extensions", ".cache", "downloads")
		if err := os.MkdirAll(downloadDir, 0o755); err != nil {
			return nil, err
		}
		tmpFile, err := os.CreateTemp(downloadDir, "extension-url-download-*.zip")
		if err != nil {
			return nil, err
		}
		zipPath := tmpFile.Name()
		tmpFile.Close()
		defer func() {
			if pathExists(zipPath) {
				_ = os.Remove(zipPath)
			}
		}()

		dlCatalog := NewExtensionCatalog(projectRoot)
		downloadURL := fromURL
		var extraHeaders map[string]string
		if resolved, ok := dlCatalog.resolveGithubReleaseAssetAPIURL(downloadURL, 60); ok {
			downloadURL = resolved
			extraHeaders = map[string]string{"Accept": "application/octet-stream"}
		}

		resp, oerr := dlCatalog.openURL(downloadURL, 60, extraHeaders)
		if oerr != nil {
			printErr(fmt.Sprintf("Failed to download from %s: %s", safeURL, escapeMarkup(oerr.Error())))
			return nil, exit(1)
		}
		zipData, rerr := io.ReadAll(resp)
		resp.Close()
		if rerr != nil {
			printErr(fmt.Sprintf("Failed to download from %s: %s", safeURL, escapeMarkup(rerr.Error())))
			return nil, exit(1)
		}

		if !isZipData(zipData) {
			printErr(fmt.Sprintf(
				"%s did not return a ZIP archive (got %d bytes). This usually means the request "+
					"was not authenticated and a login/HTML page was returned. "+
					"Verify the URL is correct and that credentials for its host "+
					"are configured in ~/.specify/auth.json.", safeURL, len(zipData)))
			return nil, exit(1)
		}

		if err := os.WriteFile(zipPath, zipData, 0o644); err != nil {
			return nil, err
		}
		return manager.InstallFromZip(zipPath, speckitVersion, priority, force)
	}

	// Try bundled extensions first (shipped with spec-kit).
	bundledPath := assets.LocateBundledExtension(extension)
	if bundledPath != "" {
		return installBundled(bundledPath)
	}

	// Install from catalog (also resolves display names to IDs).
	catalog := NewExtensionCatalog(projectRoot)
	extInfo, catalogErr, exitErr := resolveCatalogExtension(extension, catalog, "add")
	if exitErr != nil {
		return nil, exitErr
	}
	if catalogErr != nil {
		printErr(fmt.Sprintf("Could not query extension catalog: %s", escapeMarkup(catalogErr.Error())))
		return nil, exit(1)
	}
	if extInfo == nil {
		printErr(fmt.Sprintf("Extension '%s' not found in catalog", safeExtension))
		console.Print("\nSearch available extensions:")
		console.Print("  specify extension search")
		return nil, exit(1)
	}

	// If catalog resolved a display name to an ID, check bundled again.
	resolvedID := pyStr(extInfo["id"])
	if resolvedID != extension {
		bundledPath = assets.LocateBundledExtension(resolvedID)
		if bundledPath != "" {
			return installBundled(bundledPath)
		}
	}

	// Bundled extensions without a download URL must come from the local package.
	if pyBool(getOr(extInfo, "bundled", nil)) && !pyBool(getOr(extInfo, "download_url", nil)) {
		printErr(fmt.Sprintf(
			"Extension '%s' is bundled with spec-kit but could not be found in the installed package.",
			escapeMarkup(pyStr(extInfo["id"]))))
		console.Print("\nThis usually means the spec-kit installation is incomplete or corrupted.")
		console.Print("Try reinstalling spec-kit:")
		console.Print("  " + REINSTALL_COMMAND)
		return nil, exit(1)
	}

	// Enforce install_allowed policy.
	if !getBoolOr(extInfo, "_install_allowed", true) {
		catalogName := escapeMarkup(pyStr(getOr(extInfo, "_catalog_name", "community")))
		printErr(fmt.Sprintf(
			"'%s' is available in the '%s' catalog but installation is not allowed from that catalog.",
			safeExtension, catalogName))
		console.Print(fmt.Sprintf(
			"\nTo enable installation, add '%s' to an approved catalog "+
				"(install_allowed: true) in .specify/extension-catalogs.yml.", safeExtension))
		return nil, exit(1)
	}

	// Download extension ZIP (use resolved ID, not original argument).
	extensionID := pyStr(extInfo["id"])
	console.Print(fmt.Sprintf("Downloading %s v%s...",
		escapeMarkup(pyStr(getOr(extInfo, "name", nil))), escapeMarkup(pyStr(getOr(extInfo, "version", "unknown")))))
	zipPath, derr := catalog.DownloadExtension(extensionID, "")
	if derr != nil {
		return nil, derr
	}
	defer func() {
		if pathExists(zipPath) {
			_ = os.Remove(zipPath)
		}
	}()
	return manager.InstallFromZip(zipPath, speckitVersion, priority, force)
}

// printInstallError classifies a manager install error and prints it exactly as
// the Python except-clause chain does (ValidationError, then CompatibilityError,
// then ExtensionError). Any other error propagates unhandled.
func printInstallError(err error) error {
	var ve *ValidationError
	if errors.As(err, &ve) {
		console.Print("\n[red]Validation Error:[/red] " + escapeMarkup(ve.Message))
		return exit(1)
	}
	var ce *CompatibilityError
	if errors.As(err, &ce) {
		console.Print("\n[red]Compatibility Error:[/red] " + escapeMarkup(ce.Message))
		return exit(1)
	}
	var ee *ExtensionError
	if errors.As(err, &ee) {
		console.Print("\n[red]Error:[/red] " + escapeMarkup(ee.Message))
		return exit(1)
	}
	return err
}

// materializeBundledExtension writes an embedded bundled extension tree
// (assets.CorePack at embeddedPath, e.g. "extensions/<id>") into a fresh temp
// directory and returns its path. The caller owns cleanup. This bridges the
// Python _locate_bundled_extension (an on-disk package path) to the embedded FS.
func materializeBundledExtension(embeddedPath string) (string, error) {
	tmp, err := os.MkdirTemp("", "speckit-ext-bundled-")
	if err != nil {
		return "", err
	}
	fsys := assets.CorePack()
	walkErr := fs.WalkDir(fsys, embeddedPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(embeddedPath, p)
		if rerr != nil {
			return rerr
		}
		target := tmp
		if rel != "." {
			target = filepath.Join(tmp, rel)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if walkErr != nil {
		os.RemoveAll(tmp)
		return "", walkErr
	}
	return tmp, nil
}

// isZipData reports whether b is a ZIP archive, mirroring zipfile.is_zipfile.
func isZipData(b []byte) bool {
	_, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return err == nil
}

// ---------------------------------------------------------------------------
// extension remove
// ---------------------------------------------------------------------------

func extensionRemove(extension string, keepConfig, force bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewExtensionManager(projectRoot)

	installed := manager.ListInstalled()
	extensionID, displayName, err := resolveInstalledExtension(extension, installed, "remove", false)
	if err != nil {
		return err
	}
	safeExtensionID := escapeMarkup(extensionID)

	extManifest := manager.GetExtension(extensionID)
	regMeta := manager.Registry().Get(extensionID)

	// Derive cmd_count from the registry's registered_commands (includes aliases)
	// rather than the manifest, using the max across agents.
	cmdCount := 0
	if regMeta != nil {
		if rc, ok := regMeta.GetOr("registered_commands", nil).(*OrderedJSON); ok {
			for _, agent := range rc.Keys() {
				names := validNameList(rc.GetOr(agent, nil))
				if _, isList := rc.GetOr(agent, nil).([]any); isList && len(names) > cmdCount {
					cmdCount = len(names)
				}
			}
		} else if extManifest != nil {
			cmdCount = len(extManifest.Commands())
		} else {
			cmdCount = 0
		}
	} else if extManifest != nil {
		cmdCount = len(extManifest.Commands())
	}
	skillCount := 0
	if regMeta != nil {
		skillCount = len(validNameList(regMeta.GetOr("registered_skills", nil)))
	}

	if !force {
		console.Print("\n[yellow]⚠  This will remove:[/yellow]")
		cmdPlural := "s"
		if cmdCount == 1 {
			cmdPlural = ""
		}
		console.Print(fmt.Sprintf("   • %d command%s per agent", cmdCount, cmdPlural))
		if skillCount > 0 {
			console.Print(fmt.Sprintf("   • %d agent skill(s)", skillCount))
		}
		console.Print(fmt.Sprintf("   • Extension directory: .specify/extensions/%s/", safeExtensionID))
		if !keepConfig {
			console.Print("   • Config files (will be backed up)")
		}
		console.Println()

		if !promptConfirm("Continue?") {
			console.Print("Cancelled")
			return exit(0)
		}
	}

	success, err := manager.Remove(extensionID, keepConfig)
	if err != nil {
		return err
	}

	if success {
		console.Print(fmt.Sprintf("\n[green]✓[/green] Extension '%s' removed successfully", escapeMarkup(displayName)))
		if keepConfig {
			console.Print(fmt.Sprintf("\nConfig files preserved in .specify/extensions/%s/", safeExtensionID))
		} else {
			console.Print(fmt.Sprintf("\nConfig files backed up to .specify/extensions/.backup/%s/", safeExtensionID))
		}
		console.Print(fmt.Sprintf("\nTo reinstall: specify extension add %s", safeExtensionID))
	} else {
		printErr("Failed to remove extension")
		return exit(1)
	}
	return nil
}

// ---------------------------------------------------------------------------
// extension search
// ---------------------------------------------------------------------------

func extensionSearch(query, tag, author string, verified bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewExtensionCatalog(projectRoot)

	console.Print("🔍 Searching extension catalog...")
	results, serr := catalog.Search(query, tag, author, verified)
	if serr != nil {
		console.Print(fmt.Sprintf("\n[red]Error:[/red] %s", escapeMarkup(serr.Error())))
		console.Print("\nTip: The catalog may be temporarily unavailable. Try again later.")
		return exit(1)
	}

	if len(results) == 0 {
		console.Print("\n[yellow]No extensions found matching criteria[/yellow]")
		if query != "" || tag != "" || author != "" || verified {
			console.Print("\nTry:")
			console.Print("  • Broader search terms")
			console.Print("  • Remove filters")
			console.Print("  • specify extension search (show all)")
		}
		return exit(0)
	}

	console.Print(fmt.Sprintf("\n[green]Found %d extension(s):[/green]\n", len(results)))

	for _, ext := range results {
		verifiedBadge := ""
		if pyBool(getOr(ext, "verified", nil)) {
			verifiedBadge = " [green]✓ Verified[/green]"
		}
		console.Print(fmt.Sprintf("[bold]%s[/bold] (v%s)%s",
			escapeMarkup(pyStr(ext["name"])), escapeMarkup(pyStr(ext["version"])), verifiedBadge))
		console.Print(fmt.Sprintf("  %s", escapeMarkup(pyStr(ext["description"]))))

		console.Print(fmt.Sprintf("\n  [dim]Author:[/dim] %s", escapeMarkup(pyStr(getOr(ext, "author", "Unknown")))))
		if pyBool(getOr(ext, "tags", nil)) {
			console.Print(fmt.Sprintf("  [dim]Tags:[/dim] %s", escapeMarkup(tagsJoin(ext["tags"]))))
		}

		catalogName := escapeMarkup(pyStr(getOr(ext, "_catalog_name", "")))
		installAllowed := getBoolOr(ext, "_install_allowed", true)
		if catalogName != "" {
			if installAllowed {
				console.Print(fmt.Sprintf("  [dim]Catalog:[/dim] %s", catalogName))
			} else {
				console.Print(fmt.Sprintf("  [dim]Catalog:[/dim] %s [yellow](discovery only — not installable)[/yellow]", catalogName))
			}
		}

		var stats []string
		if v, ok := ext["downloads"]; ok && v != nil {
			stats = append(stats, "Downloads: "+thousands(v))
		}
		if v, ok := ext["stars"]; ok && v != nil {
			stats = append(stats, "Stars: "+pyStr(v))
		}
		if len(stats) > 0 {
			console.Print(fmt.Sprintf("  [dim]%s[/dim]", strings.Join(stats, " | ")))
		}

		if pyBool(getOr(ext, "repository", nil)) {
			console.Print(fmt.Sprintf("  [dim]Repository:[/dim] %s", escapeMarkup(pyStr(ext["repository"]))))
		}

		safeID := escapeMarkup(pyStr(ext["id"]))
		if installAllowed {
			console.Print(fmt.Sprintf("\n  [cyan]Install:[/cyan] specify extension add %s", safeID))
		} else {
			console.Print(fmt.Sprintf("\n  [yellow]⚠[/yellow]  Not directly installable from '%s'.", catalogName))
			console.Print(fmt.Sprintf(
				"  Add to an approved catalog with install_allowed: true, "+
					"or install from a ZIP URL: specify extension add %s --from <zip-url>", safeID))
		}
		console.Println()
	}
	return nil
}

// ---------------------------------------------------------------------------
// extension info
// ---------------------------------------------------------------------------

func extensionInfo(extension string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewExtensionCatalog(projectRoot)
	manager := NewExtensionManager(projectRoot)
	installed := manager.ListInstalled()

	// Try to resolve from installed extensions first (allow_not_found).
	resolvedInstalledID, resolvedInstalledName, rerr := resolveInstalledExtension(extension, installed, "info", true)
	if rerr != nil {
		return rerr
	}

	lookupKey := extension
	if resolvedInstalledID != "" {
		lookupKey = resolvedInstalledID
	}
	extInfo, catalogErr, exitErr := resolveCatalogExtension(lookupKey, catalog, "info")
	if exitErr != nil {
		return exitErr
	}

	// Case 1: Found in catalog — show full catalog info.
	if extInfo != nil {
		printExtensionInfo(extInfo, manager)
		return nil
	}

	// Case 2: Installed locally but catalog lookup failed or not in catalog.
	if resolvedInstalledID != "" {
		extManifest := manager.GetExtension(resolvedInstalledID)
		metadata := manager.Registry().Get(resolvedInstalledID)
		metadataIsDict := metadata != nil
		if !metadataIsDict {
			console.Print(
				"[yellow]Warning:[/yellow] Extension metadata appears to be corrupted; " +
					"some information may be unavailable.")
		}
		versionStr := "unknown"
		if metadataIsDict {
			versionStr = pyStr(metadata.GetOr("version", "unknown"))
		}

		console.Print(fmt.Sprintf("\n[bold]%s[/bold] (v%s)", escapeMarkup(resolvedInstalledName), escapeMarkup(versionStr)))
		console.Print(fmt.Sprintf("ID: %s", escapeMarkup(resolvedInstalledID)))
		console.Println()

		if extManifest != nil {
			console.Print(fmt.Sprintf("%s", escapeMarkup(extManifest.Description())))
			console.Println()
			extData, _ := asStringMap(extManifest.data["extension"])
			authorVal := getOr(extData, "author", nil)
			if pyBool(authorVal) {
				console.Print(fmt.Sprintf("[dim]Author:[/dim] %s", escapeMarkup(pyStr(authorVal))))
			}
			if extManifest.Category() != "" {
				console.Print(fmt.Sprintf("[dim]Category:[/dim] %s", escapeMarkup(extManifest.Category())))
			}
			if extManifest.Effect() != "" {
				console.Print(fmt.Sprintf("[dim]Effect:[/dim] %s", escapeMarkup(extManifest.Effect())))
			}
			console.Println()

			if len(extManifest.Commands()) > 0 {
				console.Print("[bold]Commands:[/bold]")
				for _, cmd := range extManifest.Commands() {
					console.Print(fmt.Sprintf("  • %s: %s", escapeMarkup(pyStr(cmd["name"])), escapeMarkup(pyStr(getOr(cmd, "description", "")))))
				}
				console.Println()
			}
		}

		if catalogErr != nil {
			console.Print(fmt.Sprintf("[yellow]Catalog unavailable:[/yellow] %s", escapeMarkup(catalogErr.Error())))
			console.Print("[dim]Note: Using locally installed extension; catalog info could not be verified.[/dim]")
		} else {
			console.Print("[yellow]Note:[/yellow] Not found in catalog (custom/local extension)")
		}

		console.Println()
		console.Print("[green]✓ Installed[/green]")
		var priVal any
		if metadataIsDict {
			priVal = metadata.GetOr("priority", nil)
		}
		console.Print(fmt.Sprintf("[dim]Priority:[/dim] %d", normalizePriority(priVal, DefaultHookPriority)))
		console.Print(fmt.Sprintf("\nTo remove: specify extension remove %s", escapeMarkup(resolvedInstalledID)))
		return nil
	}

	// Case 3: Not found anywhere.
	if catalogErr != nil {
		printErr(fmt.Sprintf("Could not query extension catalog: %s", escapeMarkup(catalogErr.Error())))
		console.Print("\nTry again when online, or use the extension ID directly.")
	} else {
		printErr(fmt.Sprintf("Extension '%s' not found", escapeMarkup(extension)))
		console.Print("\nTry: specify extension search")
	}
	return exit(1)
}

// printExtensionInfo prints formatted extension info from catalog data. Ports
// _print_extension_info.
func printExtensionInfo(extInfo map[string]any, manager *ExtensionManager) {
	verifiedBadge := ""
	if pyBool(getOr(extInfo, "verified", nil)) {
		verifiedBadge = " [green]✓ Verified[/green]"
	}
	console.Print(fmt.Sprintf("\n[bold]%s[/bold] (v%s)%s",
		escapeMarkup(pyStr(extInfo["name"])), escapeMarkup(pyStr(extInfo["version"])), verifiedBadge))
	console.Print(fmt.Sprintf("ID: %s", escapeMarkup(pyStr(extInfo["id"]))))
	console.Println()

	console.Print(fmt.Sprintf("%s", escapeMarkup(pyStr(extInfo["description"]))))
	console.Println()

	console.Print(fmt.Sprintf("[dim]Author:[/dim] %s", escapeMarkup(pyStr(getOr(extInfo, "author", "Unknown")))))
	console.Print(fmt.Sprintf("[dim]License:[/dim] %s", escapeMarkup(pyStr(getOr(extInfo, "license", "Unknown")))))

	if pyBool(getOr(extInfo, "category", nil)) {
		console.Print(fmt.Sprintf("[dim]Category:[/dim] %s", escapeMarkup(pyStr(extInfo["category"]))))
	}
	if pyBool(getOr(extInfo, "effect", nil)) {
		console.Print(fmt.Sprintf("[dim]Effect:[/dim] %s", escapeMarkup(pyStr(extInfo["effect"]))))
	}

	if pyBool(getOr(extInfo, "_catalog_name", nil)) {
		installAllowed := getBoolOr(extInfo, "_install_allowed", true)
		installNote := ""
		if !installAllowed {
			installNote = " [yellow](discovery only)[/yellow]"
		}
		console.Print(fmt.Sprintf("[dim]Source catalog:[/dim] %s%s", escapeMarkup(pyStr(extInfo["_catalog_name"])), installNote))
	}
	console.Println()

	if reqs, ok := asStringMap(getOr(extInfo, "requires", nil)); ok && pyBool(extInfo["requires"]) {
		console.Print("[bold]Requirements:[/bold]")
		if pyBool(getOr(reqs, "speckit_version", nil)) {
			console.Print(fmt.Sprintf("  • Spec Kit: %s", escapeMarkup(pyStr(reqs["speckit_version"]))))
		}
		if toolsRaw, ok := reqs["tools"].([]any); ok {
			for _, toolRaw := range toolsRaw {
				tool, ok := asStringMap(toolRaw)
				if !ok {
					continue
				}
				toolName := escapeMarkup(pyStr(tool["name"]))
				toolVersion := escapeMarkup(pyStr(getOr(tool, "version", "any")))
				required := " (optional)"
				if pyBool(getOr(tool, "required", nil)) {
					required = " (required)"
				}
				console.Print(fmt.Sprintf("  • %s: %s%s", toolName, toolVersion, required))
			}
		}
		console.Println()
	}

	if provides, ok := asStringMap(getOr(extInfo, "provides", nil)); ok && pyBool(extInfo["provides"]) {
		console.Print("[bold]Provides:[/bold]")
		if pyBool(getOr(provides, "commands", nil)) {
			console.Print(fmt.Sprintf("  • Commands: %s", escapeMarkup(pyStr(provides["commands"]))))
		}
		if pyBool(getOr(provides, "hooks", nil)) {
			console.Print(fmt.Sprintf("  • Hooks: %s", escapeMarkup(pyStr(provides["hooks"]))))
		}
		console.Println()
	}

	if pyBool(getOr(extInfo, "tags", nil)) {
		console.Print(fmt.Sprintf("[bold]Tags:[/bold] %s", escapeMarkup(tagsJoin(extInfo["tags"]))))
		console.Println()
	}

	var stats []string
	if v, ok := extInfo["downloads"]; ok && v != nil {
		stats = append(stats, "Downloads: "+thousands(v))
	}
	if v, ok := extInfo["stars"]; ok && v != nil {
		stats = append(stats, "Stars: "+pyStr(v))
	}
	if len(stats) > 0 {
		console.Print(fmt.Sprintf("[bold]Statistics:[/bold] %s", strings.Join(stats, " | ")))
		console.Println()
	}

	console.Print("[bold]Links:[/bold]")
	if pyBool(getOr(extInfo, "repository", nil)) {
		console.Print(fmt.Sprintf("  • Repository: %s", escapeMarkup(pyStr(extInfo["repository"]))))
	}
	if pyBool(getOr(extInfo, "homepage", nil)) {
		console.Print(fmt.Sprintf("  • Homepage: %s", escapeMarkup(pyStr(extInfo["homepage"]))))
	}
	if pyBool(getOr(extInfo, "documentation", nil)) {
		console.Print(fmt.Sprintf("  • Documentation: %s", escapeMarkup(pyStr(extInfo["documentation"]))))
	}
	if pyBool(getOr(extInfo, "changelog", nil)) {
		console.Print(fmt.Sprintf("  • Changelog: %s", escapeMarkup(pyStr(extInfo["changelog"]))))
	}
	console.Println()

	isInstalled := manager.Registry().IsInstalled(pyStr(extInfo["id"]))
	installAllowed := getBoolOr(extInfo, "_install_allowed", true)
	safeID := escapeMarkup(pyStr(extInfo["id"]))
	if isInstalled {
		console.Print("[green]✓ Installed[/green]")
		metadata := manager.Registry().Get(pyStr(extInfo["id"]))
		var priVal any
		if metadata != nil {
			priVal = metadata.GetOr("priority", nil)
		}
		console.Print(fmt.Sprintf("[dim]Priority:[/dim] %d", normalizePriority(priVal, DefaultHookPriority)))
		console.Print(fmt.Sprintf("\nTo remove: specify extension remove %s", safeID))
	} else if installAllowed {
		console.Print("[yellow]Not installed[/yellow]")
		console.Print(fmt.Sprintf("\n[cyan]Install:[/cyan] specify extension add %s", safeID))
	} else {
		catalogName := escapeMarkup(pyStr(getOr(extInfo, "_catalog_name", "community")))
		console.Print("[yellow]Not installed[/yellow]")
		console.Print(fmt.Sprintf(
			"\n[yellow]⚠[/yellow]  '%s' is available in the '%s' catalog "+
				"but not in your approved catalog. Add it to .specify/extension-catalogs.yml "+
				"with install_allowed: true to enable installation.", safeID, catalogName))
	}
}

// ---------------------------------------------------------------------------
// extension update
// ---------------------------------------------------------------------------

type pendingUpdate struct {
	id        string
	name      string
	installed string
	available string
}

func extensionUpdate(extension string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewExtensionManager(projectRoot)
	catalog := NewExtensionCatalog(projectRoot)
	hookExecutor := NewHookExecutor(projectRoot)
	speckitVersion := version.Get()

	installed := manager.ListInstalled()
	var extensionsToUpdate []string
	if extension != "" {
		extensionID, _, rerr := resolveInstalledExtension(extension, installed, "update", false)
		if rerr != nil {
			return rerr
		}
		extensionsToUpdate = []string{extensionID}
	} else {
		for _, ext := range installed {
			extensionsToUpdate = append(extensionsToUpdate, pyStr(ext["id"]))
		}
	}

	if len(extensionsToUpdate) == 0 {
		console.Print("[yellow]No extensions installed[/yellow]")
		return exit(0)
	}

	console.Print("🔄 Checking for updates...\n")

	var updatesAvailable []pendingUpdate
	for _, extID := range extensionsToUpdate {
		safeExtID := escapeMarkup(extID)
		metadata := manager.Registry().Get(extID)
		if metadata == nil || !metadata.Has("version") {
			console.Print(fmt.Sprintf("⚠  %s: Registry entry corrupted or missing (skipping)", safeExtID))
			continue
		}
		installedVersion := pyStr(metadata.GetOr("version", nil))
		if !pep440ValidationRE.MatchString(strings.ToLower(strings.TrimSpace(installedVersion))) {
			console.Print(fmt.Sprintf("⚠  %s: Invalid installed version '%s' in registry (skipping)", safeExtID, escapeMarkup(installedVersion)))
			continue
		}

		extInfo, cerr := catalog.GetExtensionInfo(extID)
		if cerr != nil {
			return updateWrapError(cerr)
		}
		if extInfo == nil {
			console.Print(fmt.Sprintf("⚠  %s: Not found in catalog (skipping)", safeExtID))
			continue
		}
		if !getBoolOr(extInfo, "_install_allowed", true) {
			console.Print(fmt.Sprintf("⚠  %s: Updates not allowed from '%s' (skipping)", safeExtID, escapeMarkup(pyStr(getOr(extInfo, "_catalog_name", "catalog")))))
			continue
		}
		catalogVersion := pyStr(getOr(extInfo, "version", nil))
		if !pep440ValidationRE.MatchString(strings.ToLower(strings.TrimSpace(catalogVersion))) {
			console.Print(fmt.Sprintf("⚠  %s: Invalid catalog version '%s' (skipping)", safeExtID, escapeMarkup(catalogVersion)))
			continue
		}

		if util.VersionSatisfies(catalogVersion, ">"+installedVersion) {
			updatesAvailable = append(updatesAvailable, pendingUpdate{
				id:        extID,
				name:      pyStr(getOr(extInfo, "name", extID)),
				installed: installedVersion,
				available: catalogVersion,
			})
		} else {
			console.Print(fmt.Sprintf("✓ %s: Up to date (v%s)", safeExtID, installedVersion))
		}
	}

	if len(updatesAvailable) == 0 {
		console.Print("\n[green]All extensions are up to date![/green]")
		return exit(0)
	}

	console.Print("\n[bold]Updates available:[/bold]\n")
	for _, u := range updatesAvailable {
		console.Print(fmt.Sprintf("  • %s: %s → %s", escapeMarkup(u.id), u.installed, u.available))
	}

	console.Println()
	if !promptConfirm("Update these extensions?") {
		console.Print("Cancelled")
		return exit(0)
	}

	console.Println()
	var updatedExtensions []string
	var failedUpdates [][2]string

	for _, u := range updatesAvailable {
		safeExtName := escapeMarkup(u.name)
		console.Print(fmt.Sprintf("📦 Updating %s...", safeExtName))

		backupBase := filepath.Join(manager.extensionsDir, ".backup", u.id+"-update")
		st, upErr := doOneUpdate(manager, catalog, hookExecutor, projectRoot, u.id, speckitVersion, backupBase)
		if upErr == nil {
			console.Print(fmt.Sprintf("   [green]✓[/green] Updated to v%s", u.available))
			updatedExtensions = append(updatedExtensions, u.name)
			continue
		}

		console.Print(fmt.Sprintf("   [red]✗[/red] Failed: %s", escapeMarkup(upErr.Error())))
		failedUpdates = append(failedUpdates, [2]string{u.name, upErr.Error()})

		console.Print(fmt.Sprintf("   [yellow]↩[/yellow] Rolling back %s...", safeExtName))
		if rbErr := rollbackUpdate(manager, hookExecutor, projectRoot, u.id, st, backupBase); rbErr != nil {
			console.Print(fmt.Sprintf("   [red]✗[/red] Rollback failed: %s", escapeMarkup(rbErr.Error())))
			console.Print(fmt.Sprintf("   [dim]Backup preserved at: %s[/dim]", escapeMarkup(backupBase)))
		} else {
			console.Print("   [green]✓[/green] Rollback successful")
			if pathExists(backupBase) {
				_ = os.RemoveAll(backupBase)
			}
		}
	}

	console.Println()
	if len(updatedExtensions) > 0 {
		console.Print(fmt.Sprintf("[green]✓[/green] Successfully updated %d extension(s)", len(updatedExtensions)))
	}
	if len(failedUpdates) > 0 {
		console.Print(fmt.Sprintf("[red]✗[/red] Failed to update %d extension(s):", len(failedUpdates)))
		for _, f := range failedUpdates {
			console.Print(fmt.Sprintf("   • %s: %s", escapeMarkup(f[0]), escapeMarkup(f[1])))
		}
		return exit(1)
	}
	return nil
}

// updateWrapError classifies a catalog error raised during the update scan,
// matching the bottom-of-function except chain (ValidationError first).
func updateWrapError(err error) error {
	var ve *ValidationError
	if errors.As(err, &ve) {
		console.Print("\n[red]Validation Error:[/red] " + escapeMarkup(ve.Message))
		return exit(1)
	}
	var ee *ExtensionError
	if errors.As(err, &ee) {
		console.Print("\n[red]Error:[/red] " + escapeMarkup(ee.Message))
		return exit(1)
	}
	return err
}

// updateState carries the captured pre-update state used by rollback.
type updateState struct {
	backupRegistryEntry *OrderedJSON
	backupInstalled     any
	backupHooks         *pyyaml.Map
	backupHooksCaptured bool
}

// doOneUpdate performs a single extension update with atomic backup so a failure
// can be rolled back. It returns the captured state (for rollback) and any error.
func doOneUpdate(manager *ExtensionManager, catalog *ExtensionCatalog, hookExecutor *HookExecutor, projectRoot, extensionID, speckitVersion, backupBase string) (updateState, error) {
	backupExtDir := filepath.Join(backupBase, "extension")
	backupConfigDir := filepath.Join(backupBase, "config")

	st := updateState{}

	// 1. Backup registry entry (always).
	st.backupRegistryEntry = manager.Registry().Get(extensionID)

	// 2. Backup extension directory + config files.
	extensionDir := filepath.Join(manager.extensionsDir, extensionID)
	if pathExists(extensionDir) {
		if err := os.MkdirAll(backupBase, 0o755); err != nil {
			return st, err
		}
		if pathExists(backupExtDir) {
			_ = os.RemoveAll(backupExtDir)
		}
		if err := copyTree(extensionDir, backupExtDir, nil); err != nil {
			return st, err
		}
		configFiles, _ := filepath.Glob(filepath.Join(extensionDir, "*-config.yml"))
		localConfigFiles, _ := filepath.Glob(filepath.Join(extensionDir, "*-config.local.yml"))
		for _, cf := range append(configFiles, localConfigFiles...) {
			if err := os.MkdirAll(backupConfigDir, 0o755); err != nil {
				return st, err
			}
			_ = copyFile(cf, filepath.Join(backupConfigDir, filepath.Base(cf)))
		}
	}

	// 3. Backup hooks + installed list from extensions.yml.
	config := hookExecutor.GetProjectConfig()
	st.backupInstalled = config["installed"]
	st.backupHooks = pyyaml.NewMap()
	st.backupHooksCaptured = true
	if _, ok := config["hooks"].(*pyyaml.Map); ok {
		hooksMap := configHooks(config)
		for _, hookName := range hooksMap.Keys() {
			list, ok := hooksMap.GetOr(hookName, nil).([]any)
			if !ok {
				continue
			}
			var extHooks []any
			for _, h := range list {
				if m, ok := asStringMap(h); ok && pyStr(getOr(m, "extension", nil)) == extensionID {
					extHooks = append(extHooks, h)
				}
			}
			if len(extHooks) > 0 {
				st.backupHooks.Set(hookName, extHooks)
			}
		}
	}

	// 4. Download new version.
	zipPath, err := catalog.DownloadExtension(extensionID, "")
	if err != nil {
		return st, err
	}
	defer func() {
		if pathExists(zipPath) {
			_ = os.Remove(zipPath)
		}
	}()

	// 5. Validate extension ID from ZIP BEFORE modifying the installation.
	zipExtensionID, err := readZipExtensionID(zipPath)
	if err != nil {
		return st, err
	}
	if zipExtensionID != extensionID {
		return st, fmt.Errorf("Extension ID mismatch: expected '%s', got '%s'", extensionID, zipExtensionID)
	}

	// 6. Remove old extension (command file cleanup + registry removal).
	if _, err := manager.Remove(extensionID, true); err != nil {
		return st, err
	}

	// 7. Install new version.
	if _, err := manager.InstallFromZip(zipPath, speckitVersion, DefaultHookPriority, false); err != nil {
		return st, err
	}

	// Restore user config files after successful install.
	newExtensionDir := filepath.Join(manager.extensionsDir, extensionID)
	if pathExists(backupConfigDir) && pathExists(newExtensionDir) {
		entries, _ := os.ReadDir(backupConfigDir)
		for _, e := range entries {
			if e.Type().IsRegular() {
				_ = copyFile(filepath.Join(backupConfigDir, e.Name()), filepath.Join(newExtensionDir, e.Name()))
			}
		}
	}

	// 8. Restore metadata from backup (installed_at, priority, enabled state).
	if st.backupRegistryEntry != nil {
		current := manager.Registry().Get(extensionID)
		if current == nil {
			return st, fmt.Errorf(
				"Registry entry for '%s' missing or corrupted after install — update incomplete", extensionID)
		}
		newMeta := deepCopyOJ(current).(*OrderedJSON)
		if v, ok := st.backupRegistryEntry.Get("installed_at"); ok {
			newMeta.Set("installed_at", v)
		}
		if v, ok := st.backupRegistryEntry.Get("priority"); ok {
			newMeta.Set("priority", normalizePriority(v, DefaultHookPriority))
		}
		wasDisabled := !getBoolOr(st.backupRegistryEntry.asStringMapView(), "enabled", true)
		if wasDisabled {
			newMeta.Set("enabled", false)
		}
		if err := manager.Registry().Restore(extensionID, newMeta); err != nil {
			return st, err
		}
		if wasDisabled {
			if err := hookExecutor.DisableHooks(extensionID); err != nil {
				return st, err
			}
		}
	}

	// 9. Clean up backup on success.
	if pathExists(backupBase) {
		_ = os.RemoveAll(backupBase)
	}
	return st, nil
}

// rollbackUpdate restores the pre-update state after a failed update. Command
// files are regenerated by re-registering from the restored extension directory
// (see the file-level deviation note) rather than restored from a physical
// per-agent backup.
func rollbackUpdate(manager *ExtensionManager, hookExecutor *HookExecutor, projectRoot, extensionID string, st updateState, backupBase string) error {
	backupExtDir := filepath.Join(backupBase, "extension")
	extensionDir := filepath.Join(manager.extensionsDir, extensionID)

	// Restore extension directory.
	if pathExists(backupExtDir) {
		if pathExists(extensionDir) {
			if err := os.RemoveAll(extensionDir); err != nil {
				return err
			}
		}
		if err := copyTree(backupExtDir, extensionDir, nil); err != nil {
			return err
		}
	}

	// Regenerate command files from the restored directory.
	manifestPath := filepath.Join(extensionDir, "extension.yml")
	if pathExists(manifestPath) {
		if manifest, err := NewExtensionManifest(manifestPath); err == nil {
			reg := registrar.NewCommandRegistrar()
			note := contextNoteFor(manifest.ID())
			_, _ = reg.RegisterCommandsForAllAgents(
				manifestCommandInfos(manifest), manifest.ID(), extensionDir, projectRoot, &note, true, true)
		}
	}

	// Restore hooks + installed list in extensions.yml.
	if st.backupHooksCaptured {
		config := hookExecutor.GetProjectConfig()
		hooksMap := configHooks(config)
		for _, hookName := range hooksMap.Keys() {
			list, _ := hooksMap.GetOr(hookName, nil).([]any)
			hooksMap.Set(hookName, filterOutExtension(list, extensionID))
		}
		for _, hookName := range st.backupHooks.Keys() {
			hooks, _ := st.backupHooks.GetOr(hookName, nil).([]any)
			list, _ := hooksMap.GetOr(hookName, nil).([]any)
			hooksMap.Set(hookName, append(list, hooks...))
		}
		config["hooks"] = hooksMap
		config["installed"] = st.backupInstalled
		if err := hookExecutor.SaveProjectConfig(config); err != nil {
			return err
		}
	}

	// Restore registry entry.
	if st.backupRegistryEntry != nil {
		if err := manager.Registry().Restore(extensionID, st.backupRegistryEntry); err != nil {
			return err
		}
	}
	return nil
}

// readZipExtensionID extracts the extension.id from a downloaded ZIP, handling
// both root-level and single-top-level-subdir extension.yml layouts. Ports the
// ZIP-inspection block of extension_update.
func readZipExtensionID(zipPath string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	var manifestFile *zip.File
	for _, f := range zr.File {
		if f.Name == "extension.yml" {
			manifestFile = f
			break
		}
	}
	if manifestFile == nil {
		var candidates []*zip.File
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, "/extension.yml") && strings.Count(f.Name, "/") == 1 {
				candidates = append(candidates, f)
			}
		}
		if len(candidates) == 1 {
			manifestFile = candidates[0]
		}
	}
	if manifestFile == nil {
		return "", errors.New("Downloaded extension archive is missing 'extension.yml'")
	}

	rc, err := manifestFile.Open()
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return "", err
	}
	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if parsed == nil {
		parsed = map[string]any{}
	}
	manifestData, ok := asStringMap(normalizeYAML(parsed))
	if !ok {
		return "", errors.New("Invalid extension manifest in downloaded archive: expected YAML mapping")
	}
	extensionData, ok := asStringMap(getOr(manifestData, "extension", map[string]any{}))
	if !ok {
		return "", errors.New("Invalid extension manifest in downloaded archive: expected 'extension' mapping")
	}
	// A missing id yields "None" so the mismatch message matches Python's
	// f"got '{zip_extension_id}'" when extension_data.get("id") is None.
	return pyStr(getOr(extensionData, "id", nil)), nil
}

// registryIsInt reports whether a registry-loaded value is an integer for the
// purposes of Python's isinstance(x, int) (bool included, float excluded).
// Registry integers round-trip through JSON as json.Number.
func registryIsInt(v any) (int, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		s := string(t)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		n, err := t.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// ---------------------------------------------------------------------------
// extension enable / disable
// ---------------------------------------------------------------------------

func extensionEnable(extension string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewExtensionManager(projectRoot)
	hookExecutor := NewHookExecutor(projectRoot)

	installed := manager.ListInstalled()
	extensionID, displayName, rerr := resolveInstalledExtension(extension, installed, "enable", false)
	if rerr != nil {
		return rerr
	}

	metadata := manager.Registry().Get(extensionID)
	if metadata == nil {
		printErr(fmt.Sprintf("Extension '%s' not found in registry (corrupted state)", escapeMarkup(extensionID)))
		return exit(1)
	}

	if getBoolOr(metadata.asStringMapView(), "enabled", true) {
		console.Print(fmt.Sprintf("[yellow]Extension '%s' is already enabled[/yellow]", escapeMarkup(displayName)))
		return exit(0)
	}

	updates := NewOrderedJSON()
	updates.Set("enabled", true)
	if err := manager.Registry().Update(extensionID, updates); err != nil {
		return err
	}

	if err := setHooksEnabledFor(hookExecutor, extensionID, true); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Extension '%s' enabled", escapeMarkup(displayName)))
	return nil
}

func extensionDisable(extension string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewExtensionManager(projectRoot)
	hookExecutor := NewHookExecutor(projectRoot)

	installed := manager.ListInstalled()
	extensionID, displayName, rerr := resolveInstalledExtension(extension, installed, "disable", false)
	if rerr != nil {
		return rerr
	}

	metadata := manager.Registry().Get(extensionID)
	if metadata == nil {
		printErr(fmt.Sprintf("Extension '%s' not found in registry (corrupted state)", escapeMarkup(extensionID)))
		return exit(1)
	}

	if !getBoolOr(metadata.asStringMapView(), "enabled", true) {
		console.Print(fmt.Sprintf("[yellow]Extension '%s' is already disabled[/yellow]", escapeMarkup(displayName)))
		return exit(0)
	}

	updates := NewOrderedJSON()
	updates.Set("enabled", false)
	if err := manager.Registry().Update(extensionID, updates); err != nil {
		return err
	}

	if err := setHooksEnabledFor(hookExecutor, extensionID, false); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Extension '%s' disabled", escapeMarkup(displayName)))
	console.Print("\nCommands will no longer be available. Hooks will not execute.")
	console.Print(fmt.Sprintf("To re-enable: specify extension enable %s", escapeMarkup(extensionID)))
	return nil
}

// setHooksEnabledFor mirrors the inline enable/disable-hooks loop in
// extension_enable / extension_disable: only touch config when a "hooks" mapping
// is present (matching the Python `if "hooks" in config:` guard).
func setHooksEnabledFor(hookExecutor *HookExecutor, extensionID string, enabled bool) error {
	config := hookExecutor.GetProjectConfig()
	if _, ok := config["hooks"].(*pyyaml.Map); !ok {
		return nil
	}
	hooksMap := configHooks(config)
	for _, hookName := range hooksMap.Keys() {
		list, _ := hooksMap.GetOr(hookName, nil).([]any)
		for _, item := range list {
			if m, ok := asStringMap(item); ok {
				if s, _ := m["extension"].(string); s == extensionID {
					m["enabled"] = enabled
				}
			}
		}
	}
	return hookExecutor.SaveProjectConfig(config)
}

// ---------------------------------------------------------------------------
// extension set-priority
// ---------------------------------------------------------------------------

func extensionSetPriority(extension string, priority int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	if priority < 1 {
		printErr("Priority must be a positive integer (1 or higher)")
		return exit(1)
	}

	manager := NewExtensionManager(projectRoot)

	installed := manager.ListInstalled()
	extensionID, displayName, rerr := resolveInstalledExtension(extension, installed, "set-priority", false)
	if rerr != nil {
		return rerr
	}

	metadata := manager.Registry().Get(extensionID)
	if metadata == nil {
		printErr(fmt.Sprintf("Extension '%s' not found in registry (corrupted state)", escapeMarkup(extensionID)))
		return exit(1)
	}

	rawPriority := metadata.GetOr("priority", nil)
	// Only skip if the stored value is already an int (Python isinstance(x, int),
	// which includes bool) equal to the requested priority. Corrupted values
	// (e.g. "high", or a float) get repaired even when setting to the default.
	if pi, isInt := registryIsInt(rawPriority); isInt && pi == priority {
		console.Print(fmt.Sprintf("[yellow]Extension '%s' already has priority %d[/yellow]", escapeMarkup(displayName), priority))
		return exit(0)
	}

	oldPriority := normalizePriority(rawPriority, DefaultHookPriority)

	updates := NewOrderedJSON()
	updates.Set("priority", priority)
	if err := manager.Registry().Update(extensionID, updates); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Extension '%s' priority changed: %d → %d", escapeMarkup(displayName), oldPriority, priority))
	console.Print("\n[dim]Lower priority = higher precedence in template resolution[/dim]")
	return nil
}

// ---------------------------------------------------------------------------
// Command tree construction
// ---------------------------------------------------------------------------

// NewExtensionCommand builds the `extension` command group (with the nested
// `catalog` group), mirroring the Python Typer extension_app: it exposes
// list/add/remove/search/info/update/enable/disable/set-priority and the catalog
// list/add/remove subtree, matching every subcommand, flag, help string, and
// output line.
func NewExtensionCommand() *cobra.Command {
	extensionCmd := &cobra.Command{
		Use:           "extension",
		Short:         "Manage spec-kit extensions",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// extension list
	{
		var available, allExtensions bool
		listCmd := &cobra.Command{
			Use:   "list",
			Short: "List installed extensions.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return extensionList(available, allExtensions)
			},
		}
		listCmd.Flags().BoolVar(&available, "available", false, "Show available extensions from catalog")
		listCmd.Flags().BoolVar(&allExtensions, "all", false, "Show both installed and available")
		extensionCmd.AddCommand(listCmd)
	}

	// extension add
	{
		var dev, force bool
		var fromURL string
		var priority int
		addCmd := &cobra.Command{
			Use:   "add <extension>",
			Short: "Install an extension.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return extensionAdd(args[0], dev, fromURL, force, priority)
			},
		}
		addCmd.Flags().BoolVar(&dev, "dev", false, "Install from local directory")
		addCmd.Flags().StringVar(&fromURL, "from", "", "Install from custom URL")
		addCmd.Flags().BoolVar(&force, "force", false, "Overwrite if already installed")
		addCmd.Flags().IntVar(&priority, "priority", 10, "Resolution priority (lower = higher precedence, default 10)")
		extensionCmd.AddCommand(addCmd)
	}

	// extension remove
	{
		var keepConfig, force bool
		removeCmd := &cobra.Command{
			Use:   "remove <extension>",
			Short: "Uninstall an extension.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return extensionRemove(args[0], keepConfig, force)
			},
		}
		removeCmd.Flags().BoolVar(&keepConfig, "keep-config", false, "Don't remove config files")
		removeCmd.Flags().BoolVar(&force, "force", false, "Skip confirmation")
		extensionCmd.AddCommand(removeCmd)
	}

	// extension search
	{
		var tag, author string
		var verified bool
		searchCmd := &cobra.Command{
			Use:   "search [query]",
			Short: "Search for available extensions in catalog.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				query := ""
				if len(args) > 0 {
					query = args[0]
				}
				return extensionSearch(query, tag, author, verified)
			},
		}
		searchCmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
		searchCmd.Flags().StringVar(&author, "author", "", "Filter by author")
		searchCmd.Flags().BoolVar(&verified, "verified", false, "Show only verified extensions")
		extensionCmd.AddCommand(searchCmd)
	}

	// extension info
	extensionCmd.AddCommand(&cobra.Command{
		Use:   "info <extension>",
		Short: "Show detailed information about an extension.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return extensionInfo(args[0]) },
	})

	// extension update
	extensionCmd.AddCommand(&cobra.Command{
		Use:   "update [extension]",
		Short: "Update extension(s) to latest version.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			extension := ""
			if len(args) > 0 {
				extension = args[0]
			}
			return extensionUpdate(extension)
		},
	})

	// extension enable
	extensionCmd.AddCommand(&cobra.Command{
		Use:   "enable <extension>",
		Short: "Enable a disabled extension.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return extensionEnable(args[0]) },
	})

	// extension disable
	extensionCmd.AddCommand(&cobra.Command{
		Use:   "disable <extension>",
		Short: "Disable an extension without removing it.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return extensionDisable(args[0]) },
	})

	// extension set-priority
	extensionCmd.AddCommand(&cobra.Command{
		Use:   "set-priority <extension> <priority>",
		Short: "Set the resolution priority of an installed extension.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			priority, perr := parsePriorityArg(args[1])
			if perr != nil {
				return perr
			}
			return extensionSetPriority(args[0], priority)
		},
	})

	// extension catalog ...
	extensionCmd.AddCommand(newCatalogCommand())

	return extensionCmd
}

func newCatalogCommand() *cobra.Command {
	catalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage extension catalogs",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List all active extension catalogs.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return catalogList() },
	})

	// catalog add
	{
		var name, description string
		var priority int
		var installAllowed, noInstallAllowed bool
		addCmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Add a catalog to .specify/extension-catalogs.yml.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				// Reconcile the --install-allowed/--no-install-allowed bool pair.
				allowed := false
				if cmd.Flags().Changed("install-allowed") {
					allowed = true
				}
				if cmd.Flags().Changed("no-install-allowed") {
					allowed = false
				}
				return catalogAdd(args[0], name, priority, allowed, description)
			},
		}
		addCmd.Flags().StringVar(&name, "name", "", "Catalog name")
		_ = addCmd.MarkFlagRequired("name")
		addCmd.Flags().IntVar(&priority, "priority", 10, "Priority (lower = higher priority)")
		addCmd.Flags().BoolVar(&installAllowed, "install-allowed", false, "Allow extensions from this catalog to be installed")
		addCmd.Flags().BoolVar(&noInstallAllowed, "no-install-allowed", false, "")
		addCmd.Flags().StringVar(&description, "description", "", "Description of the catalog")
		catalogCmd.AddCommand(addCmd)
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a catalog from .specify/extension-catalogs.yml.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return catalogRemove(args[0]) },
	})

	return catalogCmd
}

// parsePriorityArg parses the required integer priority argument, mirroring
// Typer's automatic int conversion for `extension set-priority`.
func parsePriorityArg(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		printErr(fmt.Sprintf("Invalid value for priority: %s is not a valid integer", s))
		return 0, exit(2)
	}
	return n, nil
}
