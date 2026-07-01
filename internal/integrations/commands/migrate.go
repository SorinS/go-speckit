package intcommands

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/sorins/go-speckit/internal/version"
)

// This file ports src/specify_cli/integrations/_migrate_commands.py:
// switch / upgrade.

// ---------------------------------------------------------------------------
// integration switch
// ---------------------------------------------------------------------------

func integrationSwitch(target, script string, force, refreshSharedInfra bool, integrationOptions *string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	targetIntegration := getIntegration(target)
	if targetIntegration == nil {
		printErr("Unknown integration '" + target + "'")
		console.Print("Available integrations: " + strings.Join(integrations.Keys(), ", "))
		return exit(1)
	}

	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	installedKeys := intstate.InstalledIntegrationKeys(current)
	installedKey := derefOr(intstate.DefaultIntegrationKey(current))

	if installedKey == target {
		if integrationOptions != nil {
			printErr("--integration-options cannot be used when switching " +
				"to an already installed integration.")
			console.Print("Run [cyan]specify integration upgrade " + target + " --integration-options ...[/cyan] " +
				"to update managed files/options.")
			return exit(1)
		}
		if force {
			rawOptions, parsedOptions, _ := resolveIntegrationOptions(targetIntegration, current, target, nil)
			if e := setDefaultIntegrationOrExit(projectRoot, current, target, targetIntegration, installedKeys, intstate.SetDefaultOptions{
				RawOptions:            rawOptions,
				ParsedOptions:         parsedOptions,
				RefreshTemplates:      true,
				RefreshTemplatesForce: true,
			}); e != nil {
				return e
			}
			console.Print("\n[green]✓[/green] Default integration remains [bold]" + target + "[/bold]; " +
				"shared infrastructure refreshed.")
			return exit(0)
		}
		console.Print("[yellow]Integration '" + target + "' is already the default integration. Nothing to switch.[/yellow]")
		return exit(0)
	}

	if containsStr(installedKeys, target) {
		if integrationOptions != nil {
			printErr("--integration-options cannot be used when switching " +
				"to an already installed integration.")
			console.Print("Run [cyan]specify integration upgrade " + target + " --integration-options ...[/cyan] " +
				"to update managed files/options, then [cyan]specify integration use " + target + "[/cyan].")
			return exit(1)
		}
		rawOptions, parsedOptions, _ := resolveIntegrationOptions(targetIntegration, current, target, nil)
		if e := setDefaultIntegrationOrExit(projectRoot, current, target, targetIntegration, installedKeys, intstate.SetDefaultOptions{
			RawOptions:            rawOptions,
			ParsedOptions:         parsedOptions,
			RefreshTemplates:      true,
			RefreshTemplatesForce: force,
		}); e != nil {
			return e
		}
		registerExtensionsForAgent(projectRoot, target,
			"The integration switch succeeded, but installed extensions may need re-registration.")
		console.Print("\n[green]✓[/green] Default integration set to [bold]" + target + "[/bold].")
		return exit(0)
	}

	selectedScript, err := intstate.ResolveScriptType(projectRoot, script)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	// Phase 1: Uninstall current integration (if any)
	if installedKey != "" {
		currentIntegration := getIntegration(installedKey)
		manifestPath := filepath.Join(projectRoot, ".specify", "integrations", installedKey+".manifest.json")

		if currentIntegration != nil && pathExistsFollow(manifestPath) {
			console.Print("Uninstalling current integration: [cyan]" + installedKey + "[/cyan]")
			oldManifest, loadErr := manifest.Load(installedKey, projectRoot, true)
			if loadErr != nil {
				printErr("Could not read integration manifest for '" + installedKey + "': " + manifestPath)
				console.Print("[dim]" + loadErr.Error() + "[/dim]")
				console.Print("To recover, delete the unreadable manifest at " + manifestPath + ", " +
					"run [cyan]specify integration uninstall " + installedKey + "[/cyan], then retry.")
				return exit(1)
			}
			removed, skipped, terr := currentIntegration.Teardown(projectRoot, oldManifest, force)
			if terr != nil {
				return terr
			}
			if len(removed) > 0 {
				console.Print(fmt.Sprintf("  Removed %d file(s)", len(removed)))
			}
			if len(skipped) > 0 {
				console.Print(fmt.Sprintf("  [yellow]⚠[/yellow]  %d modified file(s) preserved", len(skipped)))
			}
		} else if currentIntegration == nil && pathExistsFollow(manifestPath) {
			console.Print("Uninstalling unknown integration '" + installedKey + "' via manifest")
			oldManifest, loadErr := manifest.Load(installedKey, projectRoot, true)
			if loadErr != nil {
				console.Print("[yellow]Warning:[/yellow] Could not read manifest for '" + installedKey + "': " + loadErr.Error())
			} else {
				removed, skipped, uerr := oldManifest.Uninstall(projectRoot, force)
				if uerr != nil {
					return uerr
				}
				if len(removed) > 0 {
					console.Print(fmt.Sprintf("  Removed %d file(s)", len(removed)))
				}
				if len(skipped) > 0 {
					console.Print(fmt.Sprintf("  [yellow]⚠[/yellow]  %d modified file(s) preserved", len(skipped)))
				}
			}
		} else {
			printErr("Integration '" + installedKey + "' is installed but has no manifest.")
			console.Print("Run [cyan]specify integration uninstall " + installedKey + "[/cyan] to clear metadata, " +
				"then retry [cyan]specify integration switch " + target + "[/cyan].")
			return exit(1)
		}

		unregisterExtensionsForAgent(projectRoot, installedKey,
			"Continuing with integration switch; old extension artifacts may need manual cleanup.")

		// Clear metadata so a failed Phase 2 doesn't leave stale references.
		installedKeys = removeKey(installedKeys, installedKey)
		_ = intstate.ClearInitOptionsForIntegration(projectRoot, installedKey)
		if len(installedKeys) > 0 {
			fallbackKey := installedKeys[0]
			fallbackIntegration := getIntegration(fallbackKey)
			if fallbackIntegration != nil {
				rawOptions, parsedOptions, _ := resolveIntegrationOptions(fallbackIntegration, current, fallbackKey, nil)
				if e := setDefaultIntegrationOrExit(projectRoot, current, fallbackKey, fallbackIntegration, installedKeys, intstate.SetDefaultOptions{
					RawOptions:       rawOptions,
					ParsedOptions:    parsedOptions,
					RefreshTemplates: true,
				}); e != nil {
					return e
				}
			} else {
				_ = intstate.SaveIntegrationJSON(projectRoot, fallbackKey, installedKeys, intstate.IntegrationSettings(current))
			}
		} else {
			_ = intstate.RemoveIntegrationJSON(projectRoot)
		}
		current, err = readIntegrationJSONOrExit(projectRoot)
		if err != nil {
			return err
		}
	}

	rawOptions, parsedOptions, err := resolveIntegrationOptions(targetIntegration, current, target, integrationOptions)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	// Refresh shared infrastructure to the current CLI version.
	if e := installSharedInfraOrExit(
		projectRoot, selectedScript, refreshSharedInfra,
		intstate.InvokeSeparatorForIntegration(targetIntegration, current, target, parsedOptions),
		true,
		"To overwrite customizations, re-run with "+
			"[cyan]specify integration switch ... --refresh-shared-infra[/cyan].",
	); e != nil {
		return e
	}
	if runtime.GOOS != "windows" {
		ensureExecutableScripts(projectRoot)
	}

	// Phase 2: Install target integration
	console.Print("Installing integration: [cyan]" + target + "[/cyan]")
	m := manifest.New(targetIntegration.Key(), projectRoot, version.Get(), true)

	installErr := func() error {
		if _, e := targetIntegration.Setup(targetIntegration, projectRoot, m, integrations.SetupOpts{
			ScriptType: selectedScript,
			Parsed:     parsedOptions,
		}); e != nil {
			return e
		}
		if _, e := m.Save(); e != nil {
			return e
		}
		return intstate.SetDefaultIntegration(
			projectRoot, current, targetIntegration.Key(), targetIntegration,
			dedupeAppend(installedKeys, targetIntegration.Key()),
			intstate.SetDefaultOptions{
				ScriptType:       selectedScript,
				RawOptions:       rawOptions,
				ParsedOptions:    parsedOptions,
				RefreshTemplates: true,
			})
	}()

	if installErr != nil {
		if _, _, rbErr := targetIntegration.Teardown(projectRoot, m, true); rbErr != nil {
			printCLIWarning("rollback", "integration", target, rbErr,
				"The original switch failure is still the primary error.")
		}
		if len(installedKeys) > 0 {
			fallbackKey := installedKeys[0]
			fallbackIntegration := getIntegration(fallbackKey)
			if fallbackIntegration != nil {
				rawOpts, parsedOpts, _ := resolveIntegrationOptions(fallbackIntegration, current, fallbackKey, nil)
				restoreErr := intstate.SetDefaultIntegration(
					projectRoot, current, fallbackKey, fallbackIntegration, installedKeys,
					intstate.SetDefaultOptions{
						RawOptions:       rawOpts,
						ParsedOptions:    parsedOpts,
						RefreshTemplates: true,
					})
				if restoreErr != nil {
					var ste *intstate.SharedTemplateRefreshError
					if asSharedTemplateRefresh(restoreErr, &ste) {
						console.Print("[yellow]Warning:[/yellow] Failed to restore default " +
							"integration '" + fallbackKey + "': " + restoreErr.Error())
					} else {
						return restoreErr
					}
				}
			} else {
				_ = intstate.SaveIntegrationJSON(projectRoot, fallbackKey, installedKeys, intstate.IntegrationSettings(current))
			}
		} else {
			_ = intstate.RemoveIntegrationJSON(projectRoot)
		}
		printErr("Failed to " + intstate.CLIPhaseLabel("install", "integration", target) + " during switch: " +
			intstate.CLIErrorDetail(installErr))
		return exit(1)
	}

	registerExtensionsForAgent(projectRoot, target,
		"The integration switch succeeded, but installed extensions may need re-registration.")

	name := integrationName(targetIntegration, target)
	console.Print("\n[green]✓[/green] Switched to integration '" + name + "'")
	return nil
}

// ---------------------------------------------------------------------------
// integration upgrade
// ---------------------------------------------------------------------------

func integrationUpgrade(key string, force bool, script string, integrationOptions *string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	current, err := readIntegrationJSONOrExit(projectRoot)
	if err != nil {
		return err
	}
	installedKey := derefOr(intstate.DefaultIntegrationKey(current))
	installedKeys := intstate.InstalledIntegrationKeys(current)

	if key == "" {
		if installedKey == "" {
			console.Print("[yellow]No integration is currently installed.[/yellow]")
			return exit(0)
		}
		key = installedKey
	}

	if !containsStr(installedKeys, key) {
		printErr("Integration '" + key + "' is not installed.")
		return exit(1)
	}

	integration := getIntegration(key)
	if integration == nil {
		printErr("Unknown integration '" + key + "'")
		return exit(1)
	}

	manifestPath := filepath.Join(projectRoot, ".specify", "integrations", key+".manifest.json")
	if !pathExistsFollow(manifestPath) {
		console.Print("[yellow]No manifest found for integration '" + key + "'. Nothing to upgrade.[/yellow]")
		console.Print("Run [cyan]specify integration install " + key + "[/cyan] to perform a fresh install.")
		return exit(0)
	}

	oldManifest, loadErr := manifest.Load(key, projectRoot, true)
	if loadErr != nil {
		printErr("Integration manifest for '" + key + "' is unreadable: " + loadErr.Error())
		return exit(1)
	}

	// Detect modified files via manifest hashes.
	modified, merr := oldManifest.CheckModified()
	if merr != nil {
		return merr
	}
	if len(modified) > 0 && !force {
		console.Print(fmt.Sprintf("[yellow]⚠[/yellow]  %d file(s) have been modified since installation:", len(modified)))
		for _, rel := range modified {
			console.Print("    " + rel)
		}
		console.Print("\nUse [cyan]--force[/cyan] to overwrite modified files, or resolve manually.")
		return exit(1)
	}

	selectedScript, err := intstate.ResolveIntegrationScriptType(projectRoot, current, key, script)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	rawOptions, parsedOptions, err := resolveIntegrationOptions(integration, current, key, integrationOptions)
	if err != nil {
		renderCLIError(err)
		return exit(1)
	}

	// Ensure shared infrastructure is up to date; --force overwrites existing.
	infraIntegration := integration
	infraKey := key
	infraParsed := parsedOptions
	if installedKey != "" && installedKey != key {
		defaultIntegration := getIntegration(installedKey)
		if defaultIntegration != nil {
			infraIntegration = defaultIntegration
			infraKey = installedKey
			_, infraParsed, _ = resolveIntegrationOptions(defaultIntegration, current, installedKey, nil)
		}
	}
	if e := installSharedInfraOrExit(
		projectRoot, selectedScript, force,
		intstate.InvokeSeparatorForIntegration(infraIntegration, current, infraKey, infraParsed),
		false, "",
	); e != nil {
		return e
	}
	if runtime.GOOS != "windows" {
		ensureExecutableScripts(projectRoot)
	}

	// Phase 1: Install new files (overwrites existing; old-only files remain).
	console.Print("Upgrading integration: [cyan]" + key + "[/cyan]")
	newManifest := manifest.New(key, projectRoot, version.Get(), true)

	upErr := func() error {
		if _, e := integration.Setup(integration, projectRoot, newManifest, integrations.SetupOpts{
			ScriptType: selectedScript,
			Parsed:     parsedOptions,
		}); e != nil {
			return e
		}
		settings := intstate.WithIntegrationSetting(current, key, integration, &selectedScript, rawOptions, parsedOptions)
		if installedKey == key {
			sep := intstate.InvokeSeparatorForIntegration(
				integration, map[string]any{"integration_settings": settings}, key, parsedOptions)
			if e := installSharedInfra(projectRoot, selectedScript, force, sep, true, ""); e != nil {
				return &intstate.SharedTemplateRefreshError{Key: key, Err: e}
			}
			if runtime.GOOS != "windows" {
				ensureExecutableScripts(projectRoot)
			}
		}
		if _, e := newManifest.Save(); e != nil {
			return e
		}
		if e := intstate.SaveIntegrationJSON(projectRoot, installedKey, installedKeys, settings); e != nil {
			return e
		}
		if installedKey == key {
			return intstate.UpdateInitOptionsForIntegration(projectRoot, integration, selectedScript, parsedOptions)
		}
		return intstate.RefreshInitOptionsSpeckitVersion(projectRoot)
	}()

	if upErr != nil {
		// Don't teardown — setup overwrites in-place, so teardown would delete
		// files that were working before the upgrade. Just report.
		printErr("Failed to " + intstate.CLIPhaseLabel("upgrade", "integration", key) + ".")
		console.Print("[dim]Details:[/dim] " + intstate.CLIErrorDetail(upErr))
		console.Print("[yellow]The previous integration files may still be in place.[/yellow]")
		return exit(1)
	}

	// Phase 2: Remove stale files from old manifest not present in the new one.
	oldFiles := oldManifest.Files()
	newFiles := newManifest.Files()
	exclusions := map[string]bool{}
	for p := range integration.StaleCleanupExclusions() {
		exclusions[filepath.ToSlash(p)] = true
	}
	var staleKeys []string
	for k := range oldFiles {
		if _, inNew := newFiles[k]; inNew {
			continue
		}
		if exclusions[k] {
			continue
		}
		staleKeys = append(staleKeys, k)
	}
	sort.Strings(staleKeys)
	if len(staleKeys) > 0 {
		staleManifest := manifest.New(key, projectRoot, "stale-cleanup", true)
		for _, k := range staleKeys {
			// RecordExisting records the on-disk hash; the forced Uninstall below
			// ignores hashes, so only the tracked key set matters. Files that no
			// longer exist as regular files are skipped (a minor divergence from
			// Python, which sets the raw files dict directly).
			_ = staleManifest.RecordExisting(k, false)
		}
		staleRemoved, _, cerr := staleManifest.Uninstall(projectRoot, true)
		if cerr == nil && len(staleRemoved) > 0 {
			console.Print(fmt.Sprintf("  Removed %d stale file(s) from previous install", len(staleRemoved)))
		}
	}

	registerExtensionsForAgent(projectRoot, key,
		"The integration was upgraded, but installed extensions may need re-registration.")

	name := integrationName(integration, key)
	console.Print("\n[green]✓[/green] Integration '" + name + "' upgraded successfully")
	return nil
}

// asSharedTemplateRefresh reports whether err is a *SharedTemplateRefreshError.
func asSharedTemplateRefresh(err error, target **intstate.SharedTemplateRefreshError) bool {
	if e, ok := err.(*intstate.SharedTemplateRefreshError); ok {
		*target = e
		return true
	}
	return false
}
