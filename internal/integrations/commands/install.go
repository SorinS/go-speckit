package intcommands

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/sorins/go-speckit/internal/util"
	"github.com/sorins/go-speckit/internal/version"
)

// This file ports src/specify_cli/integrations/_install_commands.py:
// install / uninstall.

// ---------------------------------------------------------------------------
// integration install
// ---------------------------------------------------------------------------

func integrationInstall(key, script string, force bool, integrationOptions *string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	integration := getIntegration(key)
	if integration == nil {
		printErr("Unknown integration '" + key + "'")
		console.Print("Available integrations: " + strings.Join(integrations.Keys(), ", "))
		return exit(1)
	}

	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	defaultKey := derefOr(intstate.DefaultIntegrationKey(current))
	installedKeys := intstate.InstalledIntegrationKeys(current)

	if containsStr(installedKeys, key) {
		console.Print("[yellow]Integration '" + key + "' is already installed.[/yellow]")
		if defaultKey == key {
			console.Print("It is already the default integration.")
		} else {
			console.Print("To make it the default integration, run " +
				"[cyan]specify integration use " + key + "[/cyan].")
		}
		console.Print("To refresh its managed files or options, run " +
			"[cyan]specify integration upgrade " + key + "[/cyan].")
		console.Print("No files were changed.")
		return exit(0)
	}

	if len(installedKeys) > 0 && !force {
		var unsafeKeys []string
		for _, installedKey := range installedKeys {
			installedIntegration := getIntegration(installedKey)
			if installedIntegration == nil || !installedIntegration.Meta().MultiInstallSafe {
				unsafeKeys = append(unsafeKeys, installedKey)
			}
		}
		if len(unsafeKeys) > 0 || !integration.Meta().MultiInstallSafe {
			printErr("Installed integrations: " + strings.Join(installedKeys, ", ") + ".")
			if defaultKey != "" {
				console.Print("Default integration: [cyan]" + defaultKey + "[/cyan].")
			}
			console.Print("Installing multiple integrations is only automatic when all involved " +
				"integrations are declared multi-install safe.")
			console.Print("To replace the default integration, run " +
				"[cyan]specify integration switch " + key + "[/cyan].")
			console.Print("To install '" + key + "' alongside the existing integrations anyway, " +
				"retry the same install command with [cyan]--force[/cyan].")
			return exit(1)
		}
	}

	selectedScript, err := intstate.ResolveScriptType(projectRoot, script)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	rawOptions, parsedOptions, err := resolveIntegrationOptions(integration, current, key, integrationOptions)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	// Ensure shared infrastructure is present, using the default integration's
	// invoke separator when one is already installed.
	infraIntegration := integration
	infraKey := key
	infraParsed := parsedOptions
	if defaultKey != "" {
		defaultIntegration := getIntegration(defaultKey)
		if defaultIntegration != nil {
			infraIntegration = defaultIntegration
			infraKey = defaultKey
			_, infraParsed, _ = resolveIntegrationOptions(defaultIntegration, current, defaultKey, nil)
		}
	}
	if err := installSharedInfraOrExit(
		projectRoot, selectedScript, false,
		intstate.InvokeSeparatorForIntegration(infraIntegration, current, infraKey, infraParsed),
		false, "",
	); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		ensureExecutableScripts(projectRoot)
	}

	m := manifest.New(integration.Key(), projectRoot, version.Get(), true)

	setupErr := func() error {
		if _, e := integration.Setup(integration, projectRoot, m, integrations.SetupOpts{
			ScriptType: selectedScript,
			Parsed:     parsedOptions,
		}); e != nil {
			return e
		}
		if _, e := m.Save(); e != nil {
			return e
		}
		newInstalled := dedupeAppend(installedKeys, integration.Key())
		newDefault := defaultKey
		if newDefault == "" {
			newDefault = integration.Key()
		}
		settings := intstate.WithIntegrationSetting(
			current, integration.Key(), integration, &selectedScript, rawOptions, parsedOptions)
		if e := intstate.SaveIntegrationJSON(projectRoot, newDefault, newInstalled, settings); e != nil {
			return e
		}
		if newDefault == integration.Key() {
			return intstate.UpdateInitOptionsForIntegration(projectRoot, integration, selectedScript, parsedOptions)
		}
		return intstate.RefreshInitOptionsSpeckitVersion(projectRoot)
	}()

	if setupErr != nil {
		if _, _, rbErr := integration.Teardown(projectRoot, m, true); rbErr != nil {
			printCLIWarning("rollback", "integration", key, rbErr,
				"The original install failure is still the primary error.")
		}
		if len(installedKeys) > 0 {
			_ = intstate.SaveIntegrationJSON(projectRoot, defaultKey, installedKeys, intstate.IntegrationSettings(current))
		} else {
			_ = intstate.RemoveIntegrationJSON(projectRoot)
		}
		printErr("Failed to " + intstate.CLIPhaseLabel("install", "integration", key) + ": " +
			intstate.CLIErrorDetail(setupErr))
		return exit(1)
	}

	name := integrationName(integration, key)
	console.Print("\n[green]✓[/green] Integration '" + name + "' installed successfully")
	if defaultKey != "" {
		console.Print("[dim]Default integration remains:[/dim] [cyan]" + defaultKey + "[/cyan]")
	}
	return nil
}

// ---------------------------------------------------------------------------
// integration uninstall
// ---------------------------------------------------------------------------

func integrationUninstall(key string, force bool) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	defaultKey := derefOr(intstate.DefaultIntegrationKey(current))
	installedKeys := intstate.InstalledIntegrationKeys(current)

	if key == "" {
		if defaultKey == "" {
			console.Print("[yellow]No integration is currently installed.[/yellow]")
			return exit(0)
		}
		key = defaultKey
	}

	if !containsStr(installedKeys, key) {
		printErr("Integration '" + key + "' is not installed.")
		return exit(1)
	}

	integration := getIntegration(key)

	manifestPath := filepath.Join(projectRoot, ".specify", "integrations", key+".manifest.json")
	if !pathExistsFollow(manifestPath) {
		console.Print("[yellow]No manifest found for integration '" + key + "'. Nothing to uninstall.[/yellow]")
		remaining := removeKey(installedKeys, key)
		newDefault := defaultKey
		if defaultKey == key {
			if len(remaining) > 0 {
				newDefault = remaining[0]
			} else {
				newDefault = ""
			}
		}
		if len(remaining) > 0 {
			if newIntegration := getIntegration(newDefault); defaultKey == key && newDefault != "" && newIntegration != nil {
				rawOptions, parsedOptions, _ := resolveIntegrationOptions(newIntegration, current, newDefault, nil)
				if e := setDefaultIntegrationOrExit(projectRoot, current, newDefault, newIntegration, remaining, intstate.SetDefaultOptions{
					RawOptions:       rawOptions,
					ParsedOptions:    parsedOptions,
					RefreshTemplates: true,
				}); e != nil {
					return e
				}
			} else {
				_ = intstate.SaveIntegrationJSON(projectRoot, newDefault, remaining, intstate.IntegrationSettings(current))
			}
		} else {
			_ = intstate.RemoveIntegrationJSON(projectRoot)
		}
		if defaultKey == key {
			_ = intstate.ClearInitOptionsForIntegration(projectRoot, key)
		}
		return exit(0)
	}

	m, loadErr := manifest.Load(key, projectRoot, true)
	if loadErr != nil {
		printErr("Integration manifest for '" + key + "' is unreadable.")
		console.Print("Manifest: " + manifestPath)
		console.Print("To recover, delete the unreadable manifest, run " +
			"[cyan]specify integration uninstall " + key + "[/cyan] to clear stale metadata, " +
			"then run [cyan]specify integration install " + key + "[/cyan] to regenerate.")
		console.Print("[dim]Details:[/dim] " + loadErr.Error())
		return exit(1)
	}

	var removed, skipped []string
	if integration == nil {
		console.Print("[yellow]Warning:[/yellow] Integration '" + key + "' not found " +
			"in registry. Falling back to manifest-based cleanup.")
		removed, skipped, err = m.Uninstall(projectRoot, force)
	} else {
		removed, skipped, err = integration.Teardown(projectRoot, m, force)
	}
	if err != nil {
		return err
	}

	remaining := removeKey(installedKeys, key)
	newDefault := defaultKey
	if defaultKey == key {
		if len(remaining) > 0 {
			newDefault = remaining[0]
		} else {
			newDefault = ""
		}
	}
	if len(remaining) > 0 {
		if newIntegration := getIntegration(newDefault); defaultKey == key && newDefault != "" && newIntegration != nil {
			rawOptions, parsedOptions, _ := resolveIntegrationOptions(newIntegration, current, newDefault, nil)
			if e := setDefaultIntegrationOrExit(projectRoot, current, newDefault, newIntegration, remaining, intstate.SetDefaultOptions{
				RawOptions:       rawOptions,
				ParsedOptions:    parsedOptions,
				RefreshTemplates: true,
			}); e != nil {
				return e
			}
		} else {
			_ = intstate.SaveIntegrationJSON(projectRoot, newDefault, remaining, intstate.IntegrationSettings(current))
		}
	} else {
		_ = intstate.RemoveIntegrationJSON(projectRoot)
	}

	if defaultKey == key {
		_ = intstate.ClearInitOptionsForIntegration(projectRoot, key)
	}

	name := key
	if integration != nil {
		name = integrationName(integration, key)
	}
	console.Print("\n[green]✓[/green] Integration '" + name + "' uninstalled")
	if len(removed) > 0 {
		console.Print(fmt.Sprintf("  Removed %d file(s)", len(removed)))
	}
	if len(skipped) > 0 {
		console.Print(fmt.Sprintf("\n[yellow]⚠[/yellow]  %d modified file(s) were preserved:", len(skipped)))
		for _, path := range skipped {
			console.Print("    " + util.DisplayProjectPath(projectRoot, path))
		}
	}
	return nil
}

// removeKey ports [x for x in installed if x != key].
func removeKey(installed []string, key string) []string {
	out := make([]string, 0, len(installed))
	for _, k := range installed {
		if k != key {
			out = append(out, k)
		}
	}
	return out
}
