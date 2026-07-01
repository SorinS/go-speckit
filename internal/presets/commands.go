// Preset command group — the `specify preset ...` CLI surface.
//
// Faithful Go port of src/specify_cli/presets/_commands.py: the Typer
// preset_app group (list/add/remove/search/resolve/info/set-priority/enable/
// disable) and its nested preset_catalog_app group (catalog list/add/remove).
// This file mirrors that tree with cobra, matching every subcommand, flag, help
// string, and user-visible output line.
//
// The Python handlers reference four package-root helpers via lazy imports:
//
//	_require_specify_project  -> requireSpecifyProject (cwd + .specify check)
//	get_speckit_version       -> version.Get
//	_locate_bundled_preset    -> assets.LocateBundledPreset (embedded FS)
//	_display_project_path     -> util.DisplayProjectPath
//
// DEVIATIONS (documented, unavoidable):
//   - Bundled preset install: Python's _locate_bundled_preset returns a real
//     on-disk Path inside the installed wheel, which install_from_directory
//     copies from. Here bundled presets live in the embedded core_pack
//     (assets.CorePack, "presets/<id>/..."), so the bundled add path
//     materializes the embedded subtree into a temp directory first, then calls
//     InstallFromDirectory. Behaviour and output are identical.
//   - `preset resolve` prints layer paths via layer.ref.path; for a bundled
//     (embedded) winning layer that path is the core_pack-relative embedded
//     path rather than an absolute wheel path (same divergence the resolver
//     documents for bundled refs).
//   - `preset search` swallows catalog errors: the Go PresetCatalog.Search
//     returns [] on any fetch failure rather than raising, so the Python
//     "[red]Error:[/red] {e}" branch cannot trigger.
//   - `--install-allowed/--no-install-allowed` is a Typer negatable bool pair;
//     cobra has no native equivalent, so both flags are registered and
//     reconciled in RunE. --help rendering of this pair diverges from Typer.
//   - Catalog YAML writes go through yaml.v3, which indents block-sequence
//     items under their key and quotes empty strings as "" (PyYAML emits them
//     flush-left and as ”). Same accepted PyYAML-vs-yaml.v3 divergence used
//     across this repo.
package presets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/authentication"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/githubhttp"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Exit handling
// ---------------------------------------------------------------------------

// exitCode carries a process exit status up to main (which dispatches on the
// Code() int method), mirroring typer.Exit(code).
type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCode) Code() int     { return e.code }

// exit returns a non-nil exit error for code, mirroring `raise typer.Exit(code)`.
func exit(code int) error { return exitCode{code: code} }

// ---------------------------------------------------------------------------
// Package-root helper ports
// ---------------------------------------------------------------------------

// requireSpecifyProject returns the current project root if it is a spec-kit
// project (has a .specify/ directory), else prints an error and exits. Ports
// specify_cli._require_specify_project.
func requireSpecifyProject() (string, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		projectRoot = "."
	}
	if isDir(filepath.Join(projectRoot, ".specify")) {
		return projectRoot, nil
	}
	console.Print("[red]Error:[/red] Not a spec-kit project (no .specify/ directory)")
	console.Print("Run this command from a spec-kit project root")
	return "", exit(1)
}

// absResolve mirrors Path(p).resolve(): it follows symlinks when the target
// exists, else falls back to an absolute, cleaned path.
func absResolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return abs
}

// sv renders a value the way a Python f-string would (str(v)) for scalar
// interpolation.
func sv(v any) string { return pyStrScalar(v) }

// mapStr mirrors dict.get(key, def) followed by str(): a present key returns
// str(value); an absent key returns def.
func mapStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		return pyStrScalar(v)
	}
	return def
}

// mapBoolDefault mirrors bool(dict.get(key, def)).
func mapBoolDefault(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		return pyBool(v)
	}
	return def
}

// joinAnyStr mirrors ", ".join(list): each element is rendered as a string.
func joinAnyStr(v any) string {
	arr, ok := v.([]any)
	if !ok {
		return ""
	}
	parts := make([]string, len(arr))
	for i, e := range arr {
		parts[i] = asString(e)
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// preset list
// ---------------------------------------------------------------------------

func presetList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewPresetManager(projectRoot)
	installed := manager.ListInstalled()

	if len(installed) == 0 {
		console.Print("[yellow]No presets installed.[/yellow]")
		console.Print("\nInstall a preset with:")
		console.Print("  [cyan]specify preset add <pack-name>[/cyan]")
		return nil
	}

	console.Print("\n[bold cyan]Installed Presets:[/bold cyan]\n")
	for _, pack := range installed {
		status := "[green]enabled[/green]"
		if !mapBoolDefault(pack, "enabled", true) {
			status = "[red]disabled[/red]"
		}
		pri := pack["priority"]
		if pri == nil {
			pri = 10
		}
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (%s) v%s — %s — priority %v",
			sv(pack["name"]), sv(pack["id"]), sv(pack["version"]), status, pri))
		console.Print("    " + sv(pack["description"]))
		if pyBool(pack["tags"]) {
			console.Print("    [dim]Tags: " + joinAnyStr(pack["tags"]) + "[/dim]")
		}
		console.Print("    [dim]Templates: " + sv(pack["template_count"]) + "[/dim]")
		console.Println()
	}
	return nil
}

// ---------------------------------------------------------------------------
// preset add
// ---------------------------------------------------------------------------

func presetAdd(presetID, fromURL, dev string, priority int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	if priority < 1 {
		console.Print("[red]Error:[/red] Priority must be a positive integer (1 or higher)")
		return exit(1)
	}

	manager := NewPresetManager(projectRoot)
	speckitVersion := version.Get()

	runErr := func() error {
		switch {
		case dev != "":
			devPath := absResolve(dev)
			if !pathExists(devPath) {
				console.Print(fmt.Sprintf("[red]Error:[/red] Directory not found: %s", dev))
				return exit(1)
			}
			console.Print(fmt.Sprintf("Installing preset from [cyan]%s[/cyan]...", devPath))
			manifest, err := manager.InstallFromDirectory(devPath, speckitVersion, priority)
			if err != nil {
				return err
			}
			console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' v%s installed (priority %d)",
				manifest.Name(), manifest.Version(), priority))
			return nil
		case fromURL != "":
			return presetAddFromURL(manager, fromURL, speckitVersion, priority)
		case presetID != "":
			return presetAddFromID(manager, projectRoot, presetID, speckitVersion, priority)
		default:
			console.Print("[red]Error:[/red] Specify a preset ID, --from URL, or --dev path")
			return exit(1)
		}
	}()

	if runErr != nil {
		if pe, ok := asPresetError(runErr); ok {
			switch pe.Kind {
			case KindCompatibility:
				console.Print("[red]Compatibility Error:[/red] " + pe.Message)
			case KindValidation:
				console.Print("[red]Validation Error:[/red] " + pe.Message)
			default:
				console.Print("[red]Error:[/red] " + pe.Message)
			}
			return exit(1)
		}
		return runErr
	}
	return nil
}

// isAllowedDownloadURL ports the _is_allowed_download_url closure: HTTPS with a
// hostname, or HTTP for localhost/loopback.
func isAllowedDownloadURL(rawurl string) bool {
	u, err := url.Parse(rawurl)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	isLoopback := host == "localhost"
	if !isLoopback {
		if ip := net.ParseIP(host); ip != nil {
			isLoopback = ip.IsLoopback()
		}
	}
	return u.Scheme == "https" || (u.Scheme == "http" && isLoopback)
}

func presetAddFromURL(manager *PresetManager, fromURL, speckitVersion string, priority int) error {
	if !isAllowedDownloadURL(fromURL) {
		console.Print("[red]Error:[/red] URL must use HTTPS with a hostname, or HTTP for localhost/loopback.")
		return exit(1)
	}
	console.Print(fmt.Sprintf("Installing preset from [cyan]%s[/cyan]...", fromURL))

	tmpdir, err := os.MkdirTemp("", "speckit-preset-url-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpdir)
	zipPath := filepath.Join(tmpdir, "preset.zip")

	downloadURL := fromURL
	var extraHeaders map[string]string
	openFn := func(u string, t int) (io.ReadCloser, error) {
		return authentication.OpenURL(u, t, nil, nil)
	}
	if resolved, ok := githubhttp.ResolveGithubReleaseAssetAPIURL(
		fromURL, openFn, 60, authentication.GithubProviderHosts()); ok {
		downloadURL = resolved
		extraHeaders = map[string]string{"Accept": "application/octet-stream"}
	}

	redirectValidator := func(oldURL, newURL string) error {
		if !isAllowedDownloadURL(newURL) {
			return errors.New("redirect target must use HTTPS with a hostname, " +
				"or HTTP for localhost/loopback")
		}
		return nil
	}

	resp, err := authentication.OpenURL(downloadURL, 60, extraHeaders, redirectValidator)
	if err != nil {
		console.Print("[red]Error:[/red] Failed to download: " + err.Error())
		return exit(1)
	}
	finalURL := resp.GetURL()
	if !isAllowedDownloadURL(finalURL) {
		resp.Close()
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset URL redirected to a disallowed URL: "+
			"%s. Redirect targets must use HTTPS with a hostname, or HTTP for localhost/loopback.", finalURL))
		return exit(1)
	}
	data, readErr := io.ReadAll(resp)
	resp.Close()
	if readErr != nil {
		console.Print("[red]Error:[/red] Failed to download: " + readErr.Error())
		return exit(1)
	}
	if err := os.WriteFile(zipPath, data, 0o644); err != nil {
		return err
	}

	manifest, err := manager.InstallFromZip(zipPath, speckitVersion, priority)
	if err != nil {
		return err
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' v%s installed (priority %d)",
		manifest.Name(), manifest.Version(), priority))
	return nil
}

func presetAddFromID(manager *PresetManager, projectRoot, presetID, speckitVersion string, priority int) error {
	// Try bundled preset first, then catalog.
	bundledPath := assets.LocateBundledPreset(presetID)
	if bundledPath != "" {
		console.Print(fmt.Sprintf("Installing bundled preset [cyan]%s[/cyan]...", presetID))
		tmpDir, err := os.MkdirTemp("", "speckit-bundled-preset-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		if err := materializeEmbeddedDir(bundledPath, tmpDir); err != nil {
			return err
		}
		manifest, err := manager.InstallFromDirectory(tmpDir, speckitVersion, priority)
		if err != nil {
			return err
		}
		console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' v%s installed (priority %d)",
			manifest.Name(), manifest.Version(), priority))
		return nil
	}

	catalog := NewPresetCatalog(projectRoot)
	packInfo := catalog.GetPackInfo(presetID)
	if packInfo == nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' not found in catalog", presetID))
		return exit(1)
	}

	// Bundled presets should have been caught above; if we reach here the
	// bundled files are missing from the installation.
	if pyBool(packInfo["bundled"]) && !pyBool(packInfo["download_url"]) {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is bundled with spec-kit "+
			"but could not be found in the installed package.", presetID))
		console.Print("\nThis usually means the spec-kit installation is incomplete or corrupted.")
		console.Print("Try reinstalling spec-kit:")
		console.Print("  " + reinstallCommand)
		return exit(1)
	}

	if !mapBoolDefault(packInfo, "_install_allowed", true) {
		catalogName := mapStr(packInfo, "_catalog_name", "unknown")
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is from the '%s' catalog "+
			"which is discovery-only (install not allowed).", presetID, catalogName))
		console.Print("Add the catalog with --install-allowed or install from the preset's repository directly with --from.")
		return exit(1)
	}

	console.Print(fmt.Sprintf("Installing preset [cyan]%s[/cyan]...", mapStr(packInfo, "name", presetID)))

	zipPath, err := catalog.DownloadPack(presetID, "")
	if err != nil {
		return err
	}
	manifest, instErr := manager.InstallFromZip(zipPath, speckitVersion, priority)
	if instErr != nil {
		if pathExists(zipPath) {
			_ = os.Remove(zipPath)
		}
		return instErr
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' v%s installed (priority %d)",
		manifest.Name(), manifest.Version(), priority))
	if pathExists(zipPath) {
		_ = os.Remove(zipPath)
	}
	return nil
}

// materializeEmbeddedDir copies the embedded core_pack subtree rooted at
// embeddedRoot (e.g. "presets/<id>") into destDir, so InstallFromDirectory (an
// OS-filesystem operation) can read it. See the bundled-install DEVIATION note.
func materializeEmbeddedDir(embeddedRoot, destDir string) error {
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
		content, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

// ---------------------------------------------------------------------------
// preset remove
// ---------------------------------------------------------------------------

func presetRemove(presetID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewPresetManager(projectRoot)

	if !manager.registry.isInstalled(presetID) {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is not installed", presetID))
		return exit(1)
	}

	ok, rmErr := manager.Remove(presetID)
	if rmErr != nil {
		return rmErr
	}
	if ok {
		console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' removed successfully", presetID))
		return nil
	}
	console.Print(fmt.Sprintf("[red]Error:[/red] Failed to remove preset '%s'", presetID))
	return exit(1)
}

// ---------------------------------------------------------------------------
// preset search
// ---------------------------------------------------------------------------

func presetSearch(query, tag, author string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewPresetCatalog(projectRoot)

	results := catalog.Search(query, tag, author)

	if len(results) == 0 {
		console.Print("[yellow]No presets found matching your criteria.[/yellow]")
		return nil
	}

	console.Print(fmt.Sprintf("\n[bold cyan]Presets (%d found):[/bold cyan]\n", len(results)))
	for _, pack := range results {
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (%s) v%s",
			mapStr(pack, "name", sv(pack["id"])), sv(pack["id"]), mapStr(pack, "version", "?")))
		console.Print("    " + mapStr(pack, "description", ""))
		if pyBool(pack["tags"]) {
			console.Print("    [dim]Tags: " + joinAnyStr(pack["tags"]) + "[/dim]")
		}
		console.Println()
	}
	return nil
}

// ---------------------------------------------------------------------------
// preset resolve
// ---------------------------------------------------------------------------

func presetResolve(templateName string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	resolver := NewPresetResolver(projectRoot)
	layers := resolver.collectAllLayers(templateName, "template")

	if len(layers) > 0 {
		// Use the highest-priority layer for display because the final output
		// may be composed and may not map to resolveWithSource's single path.
		display := layers[0]
		console.Print(fmt.Sprintf("  [bold]%s[/bold]: %s", templateName, display.ref.path))
		console.Print(fmt.Sprintf("    [dim](top layer from: %s)[/dim]", display.source))

		hasComposition := layers[0].strategy != "replace" && anyNonReplace(layers)
		if hasComposition {
			// Verify composition is actually possible.
			_, found, cerr := resolver.resolveContent(templateName, "template")
			composedIsNone := false
			if cerr != nil {
				composedIsNone = true
				console.Print(fmt.Sprintf("    [yellow]Warning: composition error: %s[/yellow]", cerr.Error()))
			} else if !found {
				composedIsNone = true
			}
			if composedIsNone {
				console.Print("    [yellow]Warning: composition cannot produce output (no base layer with 'replace' strategy)[/yellow]")
			} else {
				console.Print("    [dim]Final output is composed from multiple preset layers; the path above is the highest-priority contributing layer.[/dim]")
			}
			console.Print("\n  [bold]Composition chain:[/bold]")
			// Compute the effective base: first replace layer scanning from
			// highest priority. Only show layers from the base upward.
			effectiveBaseIdx := -1
			for idx, lyr := range layers {
				if lyr.strategy == "replace" {
					effectiveBaseIdx = idx
					break
				}
			}
			contributing := layers
			if effectiveBaseIdx != -1 {
				contributing = layers[:effectiveBaseIdx+1]
			}
			for i := 0; i < len(contributing); i++ {
				layer := contributing[len(contributing)-1-i]
				strategyLabel := layer.strategy
				if strategyLabel == "replace" && i == 0 {
					strategyLabel = "base"
				}
				console.Print(fmt.Sprintf("    %d. [%s] %s → %s", i+1, strategyLabel, layer.source, layer.ref.path))
			}
		}
		return nil
	}

	// No layers found — fall back to resolveWithSource for non-composition cases.
	result := resolver.resolveWithSource(templateName, "template")
	if result != nil {
		console.Print(fmt.Sprintf("  [bold]%s[/bold]: %s", templateName, result["path"]))
		console.Print(fmt.Sprintf("    [dim](from: %s)[/dim]", result["source"]))
	} else {
		console.Print(fmt.Sprintf("  [yellow]%s[/yellow]: not found", templateName))
		console.Print("    [dim]No template with this name exists in the resolution stack[/dim]")
	}
	return nil
}

func anyNonReplace(layers []layerInfo) bool {
	for _, l := range layers {
		if l.strategy != "replace" {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// preset info
// ---------------------------------------------------------------------------

func presetInfo(presetID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	// Check if installed locally first.
	manager := NewPresetManager(projectRoot)
	localPack := manager.GetPack(presetID)

	if localPack != nil {
		console.Print(fmt.Sprintf("\n[bold cyan]Preset: %s[/bold cyan]\n", localPack.Name()))
		console.Print("  ID:          " + localPack.ID())
		console.Print("  Version:     " + localPack.Version())
		console.Print("  Description: " + localPack.Description())
		if localPack.Author() != "" {
			console.Print("  Author:      " + localPack.Author())
		}
		if len(localPack.Tags()) > 0 {
			console.Print("  Tags:        " + joinAnyStr(localPack.Tags()))
		}
		console.Print(fmt.Sprintf("  Templates:   %d", len(localPack.Templates())))
		for _, tmpl := range localPack.Templates() {
			console.Print(fmt.Sprintf("    - %s (%s): %s",
				sv(tmpl["name"]), sv(tmpl["type"]), mapStr(tmpl, "description", "")))
		}
		preset := localPack.preset()
		if repo := asString(preset["repository"]); repo != "" {
			console.Print("  Repository:  " + repo)
		}
		if lic := asString(preset["license"]); lic != "" {
			console.Print("  License:     " + lic)
		}
		console.Print("\n  [green]Status: installed[/green]")
		// Get priority from registry.
		packMetadata := manager.registry.get(presetID)
		priority := normalizePriorityDefault(metaGet(packMetadata, "priority"))
		console.Print(fmt.Sprintf("  [dim]Priority:[/dim] %d", priority))
		console.Println()
		return nil
	}

	// Fall back to catalog.
	catalog := NewPresetCatalog(projectRoot)
	packInfo := catalog.GetPackInfo(presetID)

	if packInfo == nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' not found (not installed and not in catalog)", presetID))
		return exit(1)
	}

	console.Print(fmt.Sprintf("\n[bold cyan]Preset: %s[/bold cyan]\n", mapStr(packInfo, "name", presetID)))
	console.Print("  ID:          " + sv(packInfo["id"]))
	console.Print("  Version:     " + mapStr(packInfo, "version", "?"))
	console.Print("  Description: " + mapStr(packInfo, "description", ""))
	if pyBool(packInfo["author"]) {
		console.Print("  Author:      " + sv(packInfo["author"]))
	}
	if pyBool(packInfo["tags"]) {
		console.Print("  Tags:        " + joinAnyStr(packInfo["tags"]))
	}
	if pyBool(packInfo["repository"]) {
		console.Print("  Repository:  " + sv(packInfo["repository"]))
	}
	if pyBool(packInfo["license"]) {
		console.Print("  License:     " + sv(packInfo["license"]))
	}
	console.Print("\n  [yellow]Status: not installed[/yellow]")
	console.Print(fmt.Sprintf("  Install with: [cyan]specify preset add %s[/cyan]", presetID))
	console.Println()
	return nil
}

// ---------------------------------------------------------------------------
// preset set-priority
// ---------------------------------------------------------------------------

func presetSetPriority(presetID string, priority int) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	if priority < 1 {
		console.Print("[red]Error:[/red] Priority must be a positive integer (1 or higher)")
		return exit(1)
	}

	manager := NewPresetManager(projectRoot)

	if !manager.registry.isInstalled(presetID) {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is not installed", presetID))
		return exit(1)
	}

	metadata := manager.registry.get(presetID)
	if metadata == nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' not found in registry (corrupted state)", presetID))
		return exit(1)
	}

	rawPriority := metadata.GetOr("priority", nil)
	// Only skip if the stored value is already a valid int equal to requested
	// priority. This ensures corrupted values (e.g. "high") get repaired even
	// when setting to the default (10).
	if rawIntEquals(rawPriority, priority) {
		console.Print(fmt.Sprintf("[yellow]Preset '%s' already has priority %d[/yellow]", presetID, priority))
		return nil
	}

	oldPriority := normalizePriorityDefault(rawPriority)

	if err := manager.registry.update(presetID, wrapOrdered("priority", priority)); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' priority changed: %d → %d", presetID, oldPriority, priority))
	console.Print("\n[dim]Lower priority = higher precedence in template resolution[/dim]")
	return nil
}

// rawIntEquals mirrors `isinstance(raw, int) and raw == priority` (Python's bool
// is an int subclass; a float / non-int is never an int here).
func rawIntEquals(raw any, priority int) bool {
	switch t := raw.(type) {
	case bool:
		if t {
			return priority == 1
		}
		return priority == 0
	case int:
		return t == priority
	case int64:
		return int(t) == priority
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n) == priority
		}
		return false
	}
	return false
}

// ---------------------------------------------------------------------------
// preset enable / disable
// ---------------------------------------------------------------------------

func presetEnable(presetID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewPresetManager(projectRoot)

	if !manager.registry.isInstalled(presetID) {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is not installed", presetID))
		return exit(1)
	}

	metadata := manager.registry.get(presetID)
	if metadata == nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' not found in registry (corrupted state)", presetID))
		return exit(1)
	}

	if pyBool(metadata.GetOr("enabled", true)) {
		console.Print(fmt.Sprintf("[yellow]Preset '%s' is already enabled[/yellow]", presetID))
		return nil
	}

	if err := manager.registry.update(presetID, wrapOrdered("enabled", true)); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' enabled", presetID))
	console.Print("\nTemplates from this preset will now be included in resolution.")
	console.Print("[dim]Note: Previously registered commands/skills remain active.[/dim]")
	return nil
}

func presetDisable(presetID string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	manager := NewPresetManager(projectRoot)

	if !manager.registry.isInstalled(presetID) {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' is not installed", presetID))
		return exit(1)
	}

	metadata := manager.registry.get(presetID)
	if metadata == nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Preset '%s' not found in registry (corrupted state)", presetID))
		return exit(1)
	}

	if !pyBool(metadata.GetOr("enabled", true)) {
		console.Print(fmt.Sprintf("[yellow]Preset '%s' is already disabled[/yellow]", presetID))
		return nil
	}

	if err := manager.registry.update(presetID, wrapOrdered("enabled", false)); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Preset '%s' disabled", presetID))
	console.Print("\nTemplates from this preset will be skipped during resolution.")
	console.Print("[dim]Note: Previously registered commands/skills remain active until preset removal.[/dim]")
	console.Print(fmt.Sprintf("To re-enable: specify preset enable %s", presetID))
	return nil
}

// ---------------------------------------------------------------------------
// preset catalog list
// ---------------------------------------------------------------------------

func presetCatalogList() error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	catalog := NewPresetCatalog(projectRoot)

	activeCatalogs, err := catalog.GetActiveCatalogs()
	if err != nil {
		if isPresetValidationError(err) {
			console.Print("[red]Error:[/red] " + err.Error())
			return exit(1)
		}
		return err
	}

	console.Print("\n[bold cyan]Active Preset Catalogs:[/bold cyan]\n")
	for _, entry := range activeCatalogs {
		installStr := "[yellow]discovery only[/yellow]"
		if entry.InstallAllowed {
			installStr = "[green]install allowed[/green]"
		}
		console.Print(fmt.Sprintf("  [bold]%s[/bold] (priority %d)", entry.Name, entry.Priority))
		if entry.Description != "" {
			console.Print("     " + entry.Description)
		}
		console.Print("     URL: " + entry.URL)
		console.Print("     Install: " + installStr)
		console.Println()
	}

	configPath := filepath.Join(projectRoot, ".specify", "preset-catalogs.yml")
	home, _ := os.UserHomeDir()
	userConfigPath := filepath.Join(home, ".specify", "preset-catalogs.yml")
	if os.Getenv("SPECKIT_PRESET_CATALOG_URL") != "" {
		console.Print("[dim]Catalog configured via SPECKIT_PRESET_CATALOG_URL environment variable.[/dim]")
	} else {
		projLoaded := false
		if pathExists(configPath) {
			cats, lerr := catalog.loadCatalogConfig(configPath)
			projLoaded = lerr == nil && cats != nil
		}
		if projLoaded {
			console.Print("[dim]Config: " + util.DisplayProjectPath(projectRoot, configPath) + "[/dim]")
		} else {
			userLoaded := false
			if pathExists(userConfigPath) {
				cats, lerr := catalog.loadCatalogConfig(userConfigPath)
				userLoaded = lerr == nil && cats != nil
			}
			if userLoaded {
				console.Print("[dim]Config: ~/.specify/preset-catalogs.yml[/dim]")
			} else {
				console.Print("[dim]Using built-in default catalog stack.[/dim]")
				console.Print("[dim]Add .specify/preset-catalogs.yml to customize.[/dim]")
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// preset catalog add
// ---------------------------------------------------------------------------

func presetCatalogAdd(urlArg, name string, priority int, installAllowed bool, description string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	specifyDir := filepath.Join(projectRoot, ".specify")

	// Validate URL.
	tmpCatalog := NewPresetCatalog(projectRoot)
	if verr := tmpCatalog.ValidateCatalogURL(urlArg); verr != nil {
		console.Print("[red]Error:[/red] " + verr.Error())
		return exit(1)
	}

	configPath := filepath.Join(specifyDir, "preset-catalogs.yml")

	// Load existing config, preserving key order for the rewrite.
	var config *registrar.OrderedMap
	if pathExists(configPath) {
		raw, rerr := os.ReadFile(configPath)
		if rerr != nil {
			configLabel := util.DisplayProjectPath(projectRoot, configPath)
			console.Print(fmt.Sprintf("[red]Error:[/red] Failed to read %s: %v", configLabel, rerr))
			return exit(1)
		}
		if _, yerr := yamlSafeLoad(raw); yerr != nil {
			configLabel := util.DisplayProjectPath(projectRoot, configPath)
			console.Print(fmt.Sprintf("[red]Error:[/red] Failed to read %s: %v", configLabel, yerr))
			return exit(1)
		}
		config = parseYAMLToOM(string(raw))
	} else {
		config = registrar.NewOrderedMap()
	}

	catalogsRaw := config.GetOr("catalogs", []any{})
	catalogsList, ok := catalogsRaw.([]any)
	if !ok {
		console.Print("[red]Error:[/red] Invalid catalog config: 'catalogs' must be a list.")
		return exit(1)
	}

	// Check for duplicate name.
	for _, existing := range catalogsList {
		if em, ok := existing.(*registrar.OrderedMap); ok {
			if nv, _ := em.Get("name"); nameEquals(nv, name) {
				console.Print(fmt.Sprintf("[yellow]Warning:[/yellow] A catalog named '%s' already exists.", name))
				console.Print("Use 'specify preset catalog remove' first, or choose a different name.")
				return exit(1)
			}
		}
	}

	entry := registrar.NewOrderedMap()
	entry.Set("name", name)
	entry.Set("url", urlArg)
	entry.Set("priority", priority)
	entry.Set("install_allowed", installAllowed)
	entry.Set("description", description)
	catalogsList = append(catalogsList, entry)

	config.Set("catalogs", catalogsList)
	out, derr := dumpCatalogConfig(config)
	if derr != nil {
		return derr
	}
	if err := os.WriteFile(configPath, []byte(out), 0o644); err != nil {
		return err
	}

	installLabel := "discovery only"
	if installAllowed {
		installLabel = "install allowed"
	}
	console.Print(fmt.Sprintf("\n[green]✓[/green] Added catalog '[bold]%s[/bold]' (%s)", name, installLabel))
	console.Print("  URL: " + urlArg)
	console.Print(fmt.Sprintf("  Priority: %d", priority))
	console.Print("\nConfig saved to " + util.DisplayProjectPath(projectRoot, configPath))
	return nil
}

// ---------------------------------------------------------------------------
// preset catalog remove
// ---------------------------------------------------------------------------

func presetCatalogRemove(name string) error {
	projectRoot, err := requireSpecifyProject()
	if err != nil {
		return err
	}
	specifyDir := filepath.Join(projectRoot, ".specify")

	configPath := filepath.Join(specifyDir, "preset-catalogs.yml")
	if !pathExists(configPath) {
		console.Print("[red]Error:[/red] No preset catalog config found. Nothing to remove.")
		return exit(1)
	}

	raw, rerr := os.ReadFile(configPath)
	if rerr != nil {
		console.Print("[red]Error:[/red] Failed to read preset catalog config.")
		return exit(1)
	}
	if _, yerr := yamlSafeLoad(raw); yerr != nil {
		console.Print("[red]Error:[/red] Failed to read preset catalog config.")
		return exit(1)
	}
	config := parseYAMLToOM(string(raw))

	catalogsRaw := config.GetOr("catalogs", []any{})
	catalogsList, ok := catalogsRaw.([]any)
	if !ok {
		console.Print("[red]Error:[/red] Invalid catalog config: 'catalogs' must be a list.")
		return exit(1)
	}
	originalCount := len(catalogsList)

	filtered := []any{}
	for _, c := range catalogsList {
		em, ok := c.(*registrar.OrderedMap)
		if !ok {
			continue // non-dict entries are dropped (matches the comprehension)
		}
		if nv, _ := em.Get("name"); nameEquals(nv, name) {
			continue
		}
		filtered = append(filtered, c)
	}

	if len(filtered) == originalCount {
		console.Print(fmt.Sprintf("[red]Error:[/red] Catalog '%s' not found.", name))
		return exit(1)
	}

	config.Set("catalogs", filtered)
	out, derr := dumpCatalogConfig(config)
	if derr != nil {
		return derr
	}
	if err := os.WriteFile(configPath, []byte(out), 0o644); err != nil {
		return err
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Removed catalog '%s'", name))
	if len(filtered) == 0 {
		console.Print("\n[dim]No catalogs remain in config. Built-in defaults will be used.[/dim]")
	}
	return nil
}

// nameEquals reports whether a YAML "name" value equals the given string
// (Python: dict.get("name") == name).
func nameEquals(v any, name string) bool {
	s, ok := v.(string)
	return ok && s == name
}

// dumpCatalogConfig serializes the catalog config with ordered keys, mirroring
// yaml.safe_dump(config, default_flow_style=False, sort_keys=False,
// allow_unicode=True). See the YAML DEVIATION note.
func dumpCatalogConfig(config *registrar.OrderedMap) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(config); err != nil {
		_ = enc.Close()
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// ---------------------------------------------------------------------------
// Command tree construction
// ---------------------------------------------------------------------------

// parsePriorityArg parses a required integer priority argument, mirroring
// Typer's automatic int conversion for set-priority.
func parsePriorityArg(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		console.Print(fmt.Sprintf("[red]Error:[/red] Invalid value for 'priority': %s is not a valid integer.", pyRepr(s)))
		return 0, exit(2)
	}
	return n, nil
}

// NewPresetCommand builds the full `preset` command group, mirroring the Python
// Typer preset_app (with the nested catalog group). It exposes
// list/add/remove/search/resolve/info/set-priority/enable/disable and the
// catalog subtree, matching every Python subcommand, flag, help string, and
// output line.
func NewPresetCommand() *cobra.Command {
	presetCmd := &cobra.Command{
		Use:           "preset",
		Short:         "Manage spec-kit presets",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// preset list
	presetCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List installed presets.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return presetList() },
	})

	// preset add
	{
		var fromURL, dev string
		var priority int
		addCmd := &cobra.Command{
			Use:   "add [preset_id]",
			Short: "Install a preset.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				presetID := ""
				if len(args) > 0 {
					presetID = args[0]
				}
				return presetAdd(presetID, fromURL, dev, priority)
			},
		}
		addCmd.Flags().StringVar(&fromURL, "from", "", "Install from a URL (ZIP file)")
		addCmd.Flags().StringVar(&dev, "dev", "", "Install from local directory (development mode)")
		addCmd.Flags().IntVar(&priority, "priority", 10, "Resolution priority (lower = higher precedence, default 10)")
		presetCmd.AddCommand(addCmd)
	}

	// preset remove
	presetCmd.AddCommand(&cobra.Command{
		Use:   "remove <preset_id>",
		Short: "Remove an installed preset.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetRemove(args[0]) },
	})

	// preset search
	{
		var tag, author string
		searchCmd := &cobra.Command{
			Use:   "search [query]",
			Short: "Search for presets in the catalog.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				query := ""
				if len(args) > 0 {
					query = args[0]
				}
				return presetSearch(query, tag, author)
			},
		}
		searchCmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
		searchCmd.Flags().StringVar(&author, "author", "", "Filter by author")
		presetCmd.AddCommand(searchCmd)
	}

	// preset resolve
	presetCmd.AddCommand(&cobra.Command{
		Use:   "resolve <template_name>",
		Short: "Show which template will be resolved for a given name.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetResolve(args[0]) },
	})

	// preset info
	presetCmd.AddCommand(&cobra.Command{
		Use:   "info <preset_id>",
		Short: "Show detailed information about a preset.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetInfo(args[0]) },
	})

	// preset set-priority
	presetCmd.AddCommand(&cobra.Command{
		Use:   "set-priority <preset_id> <priority>",
		Short: "Set the resolution priority of an installed preset.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			priority, err := parsePriorityArg(args[1])
			if err != nil {
				return err
			}
			return presetSetPriority(args[0], priority)
		},
	})

	// preset enable
	presetCmd.AddCommand(&cobra.Command{
		Use:   "enable <preset_id>",
		Short: "Enable a disabled preset.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetEnable(args[0]) },
	})

	// preset disable
	presetCmd.AddCommand(&cobra.Command{
		Use:   "disable <preset_id>",
		Short: "Disable a preset without removing it.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetDisable(args[0]) },
	})

	// preset catalog ...
	presetCmd.AddCommand(newPresetCatalogCommand())

	return presetCmd
}

func newPresetCatalogCommand() *cobra.Command {
	catalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage preset catalogs",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// preset catalog list
	catalogCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List all active preset catalogs.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return presetCatalogList() },
	})

	// preset catalog add
	{
		var name, description string
		var priority int
		var installAllowed, noInstallAllowed bool
		addCmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Add a catalog to .specify/preset-catalogs.yml.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				// Reconcile the negatable --install-allowed/--no-install-allowed
				// pair (default False).
				final := installAllowed
				if cmd.Flags().Changed("no-install-allowed") && !cmd.Flags().Changed("install-allowed") {
					final = false
				}
				return presetCatalogAdd(args[0], name, priority, final, description)
			},
		}
		addCmd.Flags().StringVar(&name, "name", "", "Catalog name")
		addCmd.Flags().IntVar(&priority, "priority", 10, "Priority (lower = higher priority)")
		addCmd.Flags().BoolVar(&installAllowed, "install-allowed", false, "Allow presets from this catalog to be installed")
		addCmd.Flags().BoolVar(&noInstallAllowed, "no-install-allowed", false, "Allow presets from this catalog to be installed")
		addCmd.Flags().StringVar(&description, "description", "", "Description of the catalog")
		_ = addCmd.MarkFlagRequired("name")
		catalogCmd.AddCommand(addCmd)
	}

	// preset catalog remove
	catalogCmd.AddCommand(&cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a catalog from .specify/preset-catalogs.yml.",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return presetCatalogRemove(args[0]) },
	})

	return catalogCmd
}
