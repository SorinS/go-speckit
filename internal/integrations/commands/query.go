package intcommands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/integrations"
	intcatalog "github.com/sorins/go-speckit/internal/integrations/catalog"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
)

// This file ports src/specify_cli/integrations/_query_commands.py:
// list / status / use / search / info and catalog list/add/remove.

// ---------------------------------------------------------------------------
// Small map accessors mirroring dict.get on the untyped catalog entry maps.
// ---------------------------------------------------------------------------

func mapStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

func mapBoolDefault(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

// mapTruthy mirrors Python `bool(m.get(key))` for the values catalog configs
// carry (bool install_allowed / description string).
func mapTruthy(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t != ""
	case nil:
		return false
	default:
		return true
	}
}

// mapStrList mirrors reading a list-of-strings field (tags), returning the
// original element ordering, coercing each element via str().
func mapStrList(m map[string]any, key string) ([]string, bool) {
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, fmt.Sprintf("%v", e))
	}
	return out, true
}

// ---------------------------------------------------------------------------
// integration list
// ---------------------------------------------------------------------------

func integrationList(catalog bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	defaultKey := derefOr(intstate.DefaultIntegrationKey(current))
	installedSet := map[string]bool{}
	for _, k := range intstate.InstalledIntegrationKeys(current) {
		installedSet[k] = true
	}

	if catalog {
		ic := intcatalog.NewIntegrationCatalog(projectRoot)
		entries, serr := ic.Search("", "", "")
		if serr != nil {
			if isCatalogError(serr) {
				printErr(serr.Error())
				return exit(1)
			}
			return serr
		}
		if len(entries) == 0 {
			console.Print("[yellow]No integrations found in catalog.[/yellow]")
			return nil
		}

		sorted := make([]map[string]any, len(entries))
		copy(sorted, entries)
		sort.SliceStable(sorted, func(i, j int) bool {
			return mapStr(sorted[i], "id", "") < mapStr(sorted[j], "id", "")
		})

		var rows [][]string
		for _, entry := range sorted {
			eid := mapStr(entry, "id", "")
			catName := mapStr(entry, "_catalog_name", "")
			installAllowed := mapBoolDefault(entry, "_install_allowed", true)
			var status string
			switch {
			case eid == defaultKey:
				status = "[green]installed (default)[/green]"
			case installedSet[eid]:
				status = "[green]installed[/green]"
			case inRegistry(eid):
				status = "built-in"
			case !installAllowed:
				status = "discovery-only"
			default:
				status = ""
			}
			safe := ""
			if inRegistry(eid) {
				if multiInstallSafe(eid) {
					safe = "yes"
				} else {
					safe = "no"
				}
			}
			rows = append(rows, []string{
				eid,
				mapStr(entry, "name", eid),
				mapStr(entry, "version", ""),
				catName,
				status,
				safe,
			})
		}
		renderTable("Integration Catalog", []tableColumn{
			{Header: "ID", Style: "cyan"},
			{Header: "Name"},
			{Header: "Version"},
			{Header: "Source"},
			{Header: "Status"},
			{Header: "Multi-install Safe"},
		}, rows)
		return nil
	}

	keys := integrations.Keys()
	if len(keys) == 0 {
		console.Print("[yellow]No integrations available.[/yellow]")
		return nil
	}

	var rows [][]string
	for _, key := range keys {
		integ := integrations.For(key)
		cfg := integ.Meta().Config
		name := cfg.Name
		if name == "" {
			name = key
		}
		var status string
		switch {
		case key == defaultKey:
			status = "[green]installed (default)[/green]"
		case installedSet[key]:
			status = "[green]installed[/green]"
		default:
			status = ""
		}
		cliReq := "no (IDE)"
		if cfg.RequiresCLI {
			cliReq = "yes"
		}
		safe := "no"
		if integ.Meta().MultiInstallSafe {
			safe = "yes"
		}
		rows = append(rows, []string{key, name, status, cliReq, safe})
	}
	renderTable("Coding Agent Integrations", []tableColumn{
		{Header: "Key", Style: "cyan"},
		{Header: "Name"},
		{Header: "Status"},
		{Header: "CLI Required"},
		{Header: "Multi-install Safe"},
	}, rows)

	if len(installedSet) > 0 {
		def := defaultKey
		if def == "" {
			def = "none"
		}
		sortedInstalled := make([]string, 0, len(installedSet))
		for k := range installedSet {
			sortedInstalled = append(sortedInstalled, k)
		}
		sort.Strings(sortedInstalled)
		console.Print(fmt.Sprintf("\n[dim]Default integration:[/dim] [cyan]%s[/cyan]", def))
		console.Print(fmt.Sprintf("[dim]Installed integrations:[/dim] [cyan]%s[/cyan]", strings.Join(sortedInstalled, ", ")))
	} else {
		console.Print("\n[yellow]No integration currently installed.[/yellow]")
		console.Print("Install one with: [cyan]specify integration install <key>[/cyan]")
	}
	return nil
}

// ---------------------------------------------------------------------------
// integration status
// ---------------------------------------------------------------------------

func printIntegrationStatusReport(report *intstate.Report) {
	statusLabel := map[string]string{
		"ok":      "[green]OK[/green]",
		"warning": "[yellow]WARNING[/yellow]",
		"error":   "[red]ERROR[/red]",
	}[report.Status]
	if statusLabel == "" {
		statusLabel = strings.ToUpper(report.Status)
	}
	installed := report.InstalledIntegrations
	escaped := make([]string, len(installed))
	for i, item := range installed {
		escaped[i] = escapeMarkup(item)
	}
	installedDisplay := strings.Join(escaped, ", ")

	console.Print("Integration status: " + statusLabel)
	console.Print("Default integration: " + escapeMarkup(orNoneStr(report.DefaultIntegration)))
	if len(installed) > 0 {
		console.Print("Installed integrations: " + installedDisplay)
	} else {
		console.Print("Installed integrations: none")
	}
	multiInstallSafeDisplay := "unknown"
	if report.MultiInstallSafe != nil {
		if *report.MultiInstallSafe {
			multiInstallSafeDisplay = "yes"
		} else {
			multiInstallSafeDisplay = "no"
		}
	}
	console.Print("Multi-install safe: " + multiInstallSafeDisplay)
	console.Print("Shared templates target alignment: " + escapeMarkup(orNoneStr(report.SharedTemplatesTargetAlignment)))
	console.Print(fmt.Sprintf("Modified managed files: %d", report.ModifiedManagedFiles))
	console.Print(fmt.Sprintf("Missing managed files: %d", report.MissingManagedFiles))
	console.Print(fmt.Sprintf("Invalid manifest paths: %d", report.InvalidManifestPaths))
	console.Print(fmt.Sprintf("Unchecked manifests: %d", report.UncheckedManifests))

	if len(report.Findings) == 0 {
		return
	}

	console.Println()
	console.Print("[bold]Findings:[/bold]")
	for _, item := range report.Findings {
		severityLabel := map[string]string{
			"error":   "[red]error[/red]",
			"warning": "[yellow]warning[/yellow]",
		}[item.Severity]
		if severityLabel == "" {
			severityLabel = item.Severity
		}
		prefix := "- " + severityLabel + " " + escapeMarkup(item.Code)
		if item.Integration != "" {
			prefix += " (" + escapeMarkup(item.Integration) + ")"
		}
		console.Print(prefix + ": " + escapeMarkup(item.Message))
		if item.Suggestion != "" {
			console.Print("  Suggestion: " + escapeMarkup(item.Suggestion))
		}
	}
}

// orNoneStr mirrors `str(value or 'none')` for an Optional[str].
func orNoneStr(p *string) string {
	if p == nil || *p == "" {
		return "none"
	}
	return *p
}

func integrationStatus(jsonOutput bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	report := intstate.BuildIntegrationStatusReport(projectRoot)

	if jsonOutput {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
		// enc.Encode appends a trailing newline, matching typer.echo(json.dumps(...)).
		fmt.Fprint(os.Stdout, buf.String())
	} else {
		printIntegrationStatusReport(report)
	}

	if report.Status == "error" {
		return exit(1)
	}
	return nil
}

// ---------------------------------------------------------------------------
// integration use
// ---------------------------------------------------------------------------

func integrationUse(key string, force bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	installedKeys := intstate.InstalledIntegrationKeys(current)
	if !containsStr(installedKeys, key) {
		printErr("Integration '" + key + "' is not installed.")
		if len(installedKeys) > 0 {
			console.Print("[yellow]Installed integrations:[/yellow] " + strings.Join(installedKeys, ", "))
		} else {
			console.Print("Install one with: [cyan]specify integration install <key>[/cyan]")
		}
		return exit(1)
	}

	integration := getIntegration(key)
	if integration == nil {
		printErr("Unknown integration '" + key + "'")
		return exit(1)
	}

	rawOptions, parsedOptions, _ := resolveIntegrationOptions(integration, current, key, nil)
	if err := setDefaultIntegrationOrExit(projectRoot, current, key, integration, installedKeys, intstate.SetDefaultOptions{
		RawOptions:            rawOptions,
		ParsedOptions:         parsedOptions,
		RefreshTemplates:      true,
		RefreshTemplatesForce: force,
		RefreshHint: "To overwrite customizations, re-run with " +
			"[cyan]specify integration use " + key + " --force[/cyan].",
	}); err != nil {
		return err
	}
	registerExtensionsForAgent(projectRoot, key,
		"The integration was selected, but installed extensions may need re-registration.")
	console.Print("[green]✓[/green] Default integration set to [bold]" + key + "[/bold].")
	return nil
}

// ---------------------------------------------------------------------------
// integration search
// ---------------------------------------------------------------------------

func integrationSearch(query, tag, author string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	integrationConfig, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	installedKey := derefOr(intstate.DefaultIntegrationKey(integrationConfig))
	catalog := intcatalog.NewIntegrationCatalog(projectRoot)

	results, serr := catalog.Search(query, tag, author)
	if serr != nil {
		if isValidationError(serr) {
			printErr(serr.Error())
			console.Print("\nTip: Check the configuration file path shown above for invalid catalog configuration " +
				"(for example, .specify/integration-catalogs.yml or ~/.specify/integration-catalogs.yml).")
			return exit(1)
		}
		if isCatalogError(serr) {
			printErr(serr.Error())
			if strings.TrimSpace(os.Getenv("SPECKIT_INTEGRATION_CATALOG_URL")) != "" {
				console.Print("\nTip: Check the SPECKIT_INTEGRATION_CATALOG_URL environment variable for an invalid " +
					"catalog URL, or unset it to use the configured catalog files " +
					"(.specify/integration-catalogs.yml or ~/.specify/integration-catalogs.yml).")
			} else {
				console.Print("\nTip: The catalog may be temporarily unavailable. Try again later.")
			}
			return exit(1)
		}
		return serr
	}

	if len(results) == 0 {
		console.Print("\n[yellow]No integrations found matching criteria[/yellow]")
		if query != "" || tag != "" || author != "" {
			console.Print("\nTry:")
			console.Print("  • Broader search terms")
			console.Print("  • Remove filters")
			console.Print("  • specify integration search (show all)")
		}
		return nil
	}

	sorted := make([]map[string]any, len(results))
	copy(sorted, results)
	sort.SliceStable(sorted, func(i, j int) bool {
		return mapStr(sorted[i], "id", "") < mapStr(sorted[j], "id", "")
	})

	console.Print(fmt.Sprintf("\n[green]Found %d integration(s):[/green]\n", len(results)))
	for _, integ := range sorted {
		iid := mapStr(integ, "id", "?")
		name := mapStr(integ, "name", iid)
		version := mapStr(integ, "version", "?")
		console.Print(fmt.Sprintf("[bold]%s[/bold] (%s) v%s", name, iid, version))
		desc := mapStr(integ, "description", "")
		if desc != "" {
			console.Print("  " + desc)
		}

		console.Print("\n  [dim]Author:[/dim] " + mapStr(integ, "author", "Unknown"))
		if tags, ok := mapStrList(integ, "tags"); ok && len(tags) > 0 {
			console.Print("  [dim]Tags:[/dim] " + strings.Join(tags, ", "))
		}

		catName := mapStr(integ, "_catalog_name", "")
		installAllowed := mapBoolDefault(integ, "_install_allowed", true)
		if catName != "" {
			if installAllowed {
				console.Print("  [dim]Catalog:[/dim] " + catName)
			} else {
				console.Print("  [dim]Catalog:[/dim] " + catName +
					" [yellow](discovery only — not installable)[/yellow]")
			}
		}

		switch {
		case iid == installedKey:
			console.Print("\n  [green]✓ Installed[/green] (currently active)")
		case inRegistry(iid):
			console.Print("\n  [cyan]Install:[/cyan] specify integration install " + iid)
		case installAllowed:
			console.Print("\n  [yellow]Found in catalog.[/yellow] Only built-in integration IDs " +
				"can be installed with 'specify integration install'.")
		default:
			console.Print("\n  [yellow]⚠[/yellow]  Not directly installable from '" + catName + "'.")
		}
		console.Println()
	}
	return nil
}

// ---------------------------------------------------------------------------
// integration info
// ---------------------------------------------------------------------------

func integrationInfo(integrationID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := intcatalog.NewIntegrationCatalog(projectRoot)
	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	installedKey := derefOr(intstate.DefaultIntegrationKey(current))

	info, infoErr := catalog.GetIntegrationInfo(integrationID)
	var catalogError error
	if infoErr != nil {
		info = nil
		catalogError = infoErr
	}

	if info != nil {
		name := mapStr(info, "name", integrationID)
		version := mapStr(info, "version", "?")
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s) v%s", name, integrationID, version))
		if desc := mapStr(info, "description", ""); desc != "" {
			console.Print("  " + desc)
		}
		console.Println()

		console.Print("  [dim]Author:[/dim] " + mapStr(info, "author", "Unknown"))
		if lic := mapStr(info, "license", ""); lic != "" {
			console.Print("  [dim]License:[/dim] " + lic)
		}

		if tags, ok := mapStrList(info, "tags"); ok && len(tags) > 0 {
			console.Print("  [dim]Tags:[/dim] " + strings.Join(tags, ", "))
		}

		catName := mapStr(info, "_catalog_name", "")
		installAllowed := mapBoolDefault(info, "_install_allowed", true)
		if catName != "" {
			installNote := ""
			if !installAllowed {
				installNote = " [yellow](discovery only)[/yellow]"
			}
			console.Print("  [dim]Source catalog:[/dim] " + catName + installNote)
		}

		if repo := mapStr(info, "repository", ""); repo != "" {
			console.Print("  [dim]Repository:[/dim] " + repo)
		}

		if integrationID == installedKey {
			console.Print("\n  [green]✓ Installed[/green] (currently active)")
		} else if inRegistry(integrationID) {
			console.Print("\n  [dim]Built-in integration (not currently active)[/dim]")
		}
		return nil
	}

	if inRegistry(integrationID) {
		integration := integrations.For(integrationID)
		name := integrationName(integration, integrationID)
		console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] (%s)", name, integrationID))
		console.Print("  [dim]Built-in integration (not listed in catalog)[/dim]")
		if integrationID == installedKey {
			console.Print("\n  [green]✓ Installed[/green] (currently active)")
		}
		if catalogError != nil {
			console.Print("\n[yellow]Catalog unavailable:[/yellow] " + catalogError.Error())
		}
		return nil
	}

	if catalogError != nil {
		printErr("Could not query integration catalog: " + catalogError.Error())
		if isValidationError(catalogError) {
			console.Print("\nCheck the configuration file path shown above " +
				"(.specify/integration-catalogs.yml or ~/.specify/integration-catalogs.yml), " +
				"or use a built-in integration ID directly.")
		} else if strings.TrimSpace(os.Getenv("SPECKIT_INTEGRATION_CATALOG_URL")) != "" {
			console.Print("\nCheck whether SPECKIT_INTEGRATION_CATALOG_URL is set correctly and reachable, " +
				"or unset it to use the configured catalog files, or use a built-in integration ID directly.")
		} else {
			console.Print("\nTry again when online, or use a built-in integration ID directly.")
		}
	} else {
		printErr("Integration '" + integrationID + "' not found")
		console.Print("\nTry: specify integration search")
	}
	return exit(1)
}

// ---------------------------------------------------------------------------
// integration catalog list/add/remove
// ---------------------------------------------------------------------------

func integrationCatalogList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := intcatalog.NewIntegrationCatalog(projectRoot)
	envOverride := strings.TrimSpace(os.Getenv("SPECKIT_INTEGRATION_CATALOG_URL"))

	var projectConfigs []map[string]any
	projectConfigsIsNone := true
	var configs []map[string]any
	if envOverride != "" {
		cfgs, cerr := catalog.GetCatalogConfigs()
		if cerr != nil {
			if isCatalogError(cerr) {
				printErr(cerr.Error())
				return exit(1)
			}
			return cerr
		}
		configs = cfgs
	} else {
		pc, cerr := catalog.GetProjectCatalogConfigs()
		if cerr != nil {
			if isCatalogError(cerr) {
				printErr(cerr.Error())
				return exit(1)
			}
			return cerr
		}
		projectConfigs = pc
		projectConfigsIsNone = pc == nil
		if !projectConfigsIsNone {
			configs = projectConfigs
		} else {
			cfgs, cerr := catalog.GetCatalogConfigs()
			if cerr != nil {
				if isCatalogError(cerr) {
					printErr(cerr.Error())
					return exit(1)
				}
				return cerr
			}
			configs = cfgs
		}
	}

	console.Print("\n[bold cyan]Integration Catalog Sources:[/bold cyan]\n")
	if envOverride != "" {
		console.Print("  SPECKIT_INTEGRATION_CATALOG_URL is set; it supersedes configured catalog files.")
		console.Print("  Project/user catalog sources are not active while the env override is set.\n")
		console.Print("[bold]Active catalog source from environment (non-removable here):[/bold]\n")
	} else if projectConfigsIsNone {
		console.Print("  No project-level catalog sources configured.\n")
		console.Print("[bold]Active catalog sources (non-removable here):[/bold]\n")
	} else {
		console.Print("[bold]Project catalog sources (removable):[/bold]\n")
	}

	for i, cfg := range configs {
		installStatus := "[yellow]discovery only[/yellow]"
		if mapTruthy(cfg, "install_allowed") {
			installStatus = "[green]install allowed[/green]"
		}
		displayName := ""
		if raw, ok := cfg["name"]; ok && raw != nil {
			displayName = strings.TrimSpace(fmt.Sprintf("%v", raw))
		}
		if displayName == "" {
			displayName = fmt.Sprintf("catalog-%d", i+1)
		}
		if envOverride != "" || projectConfigsIsNone {
			console.Print(fmt.Sprintf("  - [bold]%s[/bold] — %s", displayName, installStatus))
		} else {
			console.Print(fmt.Sprintf("  [%d] [bold]%s[/bold] — %s", i, displayName, installStatus))
		}
		console.Print("      " + mapStr(cfg, "url", ""))
		if desc := mapStr(cfg, "description", ""); desc != "" {
			console.Print("      [dim]" + desc + "[/dim]")
		}
		console.Println()
	}
	return nil
}

func integrationCatalogAdd(url, name string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := intcatalog.NewIntegrationCatalog(projectRoot)

	normalizedURL := strings.TrimSpace(url)
	if err := catalog.AddCatalog(normalizedURL, name); err != nil {
		if isCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Catalog source added: " + normalizedURL)
	return nil
}

func integrationCatalogRemove(index int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := intcatalog.NewIntegrationCatalog(projectRoot)

	removedName, err := catalog.RemoveCatalog(index)
	if err != nil {
		if isCatalogError(err) {
			printErr(err.Error())
			return exit(1)
		}
		return err
	}
	console.Print("[green]✓[/green] Catalog source '" + removedName + "' removed")
	return nil
}

// ---------------------------------------------------------------------------
// registry / catalog-error helpers
// ---------------------------------------------------------------------------

// inRegistry ports `key in INTEGRATION_REGISTRY`.
func inRegistry(key string) bool { return integrations.For(key) != nil }

// multiInstallSafe ports getattr(INTEGRATION_REGISTRY[key], "multi_install_safe").
func multiInstallSafe(key string) bool {
	integ := integrations.For(key)
	return integ != nil && integ.Meta().MultiInstallSafe
}

// isCatalogError reports whether err is an IntegrationCatalogError (or subclass).
func isCatalogError(err error) bool {
	var ce *intcatalog.IntegrationCatalogError
	var ve *intcatalog.IntegrationValidationError
	return errors.As(err, &ce) || errors.As(err, &ve)
}

// isValidationError reports whether err is an IntegrationValidationError.
func isValidationError(err error) bool {
	var ve *intcatalog.IntegrationValidationError
	return errors.As(err, &ve)
}

// parseIndexArg parses the catalog-remove index argument, mirroring Typer's int
// coercion (exit code 2 on a non-integer value).
func parseIndexArg(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		printErr(fmt.Sprintf("Invalid value for index: %s is not a valid integer", pyReprStr(s)))
		return 0, exit(2)
	}
	return n, nil
}

// pyReprStr renders a Python repr() of a string for the index-arg error.
func pyReprStr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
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
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
