// Package bundlercommands ports src/specify_cli/commands/bundle/__init__.py — the
// `specify bundle` command group (discover, install, and author Spec Kit
// bundles) and its nested `catalog` subgroup.
//
// This is the CLI/UX layer only (Principle I: thin commands over services). Each
// command resolves a project, builds a catalog stack, delegates to a bundler
// service, and renders output through internal/console (a faithful Rich port).
// `--json` emits machine-readable data on stdout (bypassing markup); human logs
// go through the console. Errors go to stderr via _fail so they never pollute a
// `--json` payload on stdout.
//
// ── PACKAGE-PLACEMENT DEVIATION ────────────────────────────────────────────────
// The task named internal/bundler/commands.go, but a file there is package
// `bundler` — the same package that defines BundlerError/NewError, which
// internal/bundler/{lib,models,services} all import. Importing `services` from
// package `bundler` would form bundler → services → bundler, an illegal import
// cycle. So the command group lives in this subpackage (mirroring
// internal/integrations/commands), still exposing NewBundleCommand().
// Wiring follow-up: internal/cli/stubs.go's newBundleCmd() should return
// bundlercommands.NewBundleCommand() instead of the current placeholder.
//
// ── ASSUMED DEPENDENCY SURFACE (not yet written at this assembly stage) ─────────
// This file is faithful to the Python CLI but will not compile until the
// following siblings land. They are other workers' deliverables; their names
// follow the house Go-porting convention already used in this tree
// (module funcs literal, classes→struct+New, classmethod ctors→<Type><Method>):
//
//	internal/bundler (parent error package):
//	  type BundlerError; func NewError(string) error
//	internal/bundler/services (adapters.py + catalog_stack.py):
//	  type CatalogFetcher
//	  func MakeCatalogFetcher(allowNetwork bool) CatalogFetcher
//	  type CatalogStack; type ResolvedBundle{ Entry models.CatalogEntry; Source models.CatalogSource }
//	  func CatalogStackLoad(projectRoot string, fetcher CatalogFetcher, userConfigDir string) (*CatalogStack, error)
//	  func (*CatalogStack) Search(query string) ([]ResolvedBundle, error)
//	  func (*CatalogStack) Resolve(bundleID string) (*ResolvedBundle, error)
//	  type DefaultPrimitiveInstaller (implements PrimitiveInstaller)
//	  func NewDefaultPrimitiveInstaller(allowNetwork bool) *DefaultPrimitiveInstaller
//	internal/bundler/services (validator.py + references.py):
//	  type ValidationReport{ Errors, Warnings []string }; func (*ValidationReport) OK() bool
//	  type ReferenceChecker = func(models.ComponentRef) string
//	  func MakeReferenceChecker(projectRoot string, allowNetwork bool, warnings *[]string) ReferenceChecker
//	  func ValidateManifest(manifest *models.BundleManifest, checker ReferenceChecker) *ValidationReport
//	internal/bundler/services (packager.py):
//	  type BuildResult{ ArtifactPath string; FileCount int }
//	  func BuildBundle(bundleDir, outputDir string) (*BuildResult, error)   // outputDir "" == None
//	internal/bundler/commands_impl (catalog_config.py), imported as catalogconfig:
//	  func AddSource(projectRoot, url, policy string, priority int, sourceID string) (models.CatalogSource, error)
//	  func RemoveSource(projectRoot, idOrURL string) (string, error)
//
// Symbols that DO exist today and are used directly: bundlerlib.{FindProjectRoot,
// RequireProjectRoot, ActiveIntegration}; models.{LoadRecords, BundleManifestFromFile,
// LoadSourceStack, CatalogEntry, CatalogSource, ScopeBuiltin, ComponentRef,
// InstalledBundleRecord}; services.{ResolveInstallPlan, InstallBundle, RemoveBundle,
// DetectConflicts, PrimitiveInstaller}.
package bundlercommands

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/authentication"
	bundler "github.com/sorins/go-speckit/internal/bundler"
	catalogconfig "github.com/sorins/go-speckit/internal/bundler/commands_impl"
	bundlerlib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
	"github.com/sorins/go-speckit/internal/bundler/services"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
)

// ===== process-exit + error helpers =====

// exitCode carries a process exit status up to main (which dispatches on the
// Code() int method), mirroring typer.Exit(code).
type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e exitCode) Code() int     { return e.code }

// exit returns a non-nil exit error for code, mirroring `raise typer.Exit(code)`.
func exit(code int) error { return exitCode{code: code} }

// fail ports _fail: print an actionable error to stderr and exit non-zero.
//
// Python routes this through err_console so the error never lands on stdout,
// which under --json carries the machine-readable payload and must stay
// parseable. internal/console writes to os.Stdout at call time, so we swap it
// to os.Stderr for the duration of the print (the same technique the workflows
// port uses for _stdout_to_stderr_when).
func fail(message string) error {
	saved := os.Stdout
	os.Stdout = os.Stderr
	console.Print("[red]Error:[/red] " + message)
	os.Stdout = saved
	return exit(1)
}

// failIfBundler mirrors `except BundlerError as exc: _fail(str(exc)); return`.
// A BundlerError is turned into a _fail (exit 1); any other error propagates,
// matching Python where non-BundlerError exceptions are not caught here.
func failIfBundler(err error) error {
	var be *bundler.BundlerError
	if errors.As(err, &be) {
		return fail(be.Error())
	}
	return err
}

// ===== small helpers =====

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

func cwd() string {
	if d, err := os.Getwd(); err == nil {
		return d
	}
	return "."
}

func pathOr(path, def string) string {
	if path == "" {
		return def
	}
	return path
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

func isFile(p string) bool { fi, err := os.Stat(p); return err == nil && !fi.IsDir() }

// absClean mirrors Path(...).resolve() closely enough for the build/validate
// paths: an absolute, cleaned path.
func absClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// expandUser mirrors Path(arg).expanduser(): expand a leading ~ to the home dir.
func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return p
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

// projectRootOrCwd mirrors `find_project_root() or Path.cwd()`.
func projectRootOrCwd() string {
	if root, ok := bundlerlib.FindProjectRoot(""); ok {
		return root
	}
	return cwd()
}

// userConfigDir ports _user_config_dir: user-scope Spec Kit config lives under
// ~/.specify (same convention as auth.json and the extension/preset catalogs).
func userConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return filepath.Join(home, ".specify")
}

// activeIntegrationPtr adapts bundlerlib.ActiveIntegration to Python's
// Optional[str]: nil when the active integration cannot be determined.
func activeIntegrationPtr(projectRoot string) *string {
	if s, ok := bundlerlib.ActiveIntegration(projectRoot); ok {
		return &s
	}
	return nil
}

// activeIntegrationParam ports `detected if detected is not None else integration`.
// The Python --integration option defaults to None; in Go the flag defaults to
// "", so an empty override is treated as None (a nil pointer).
func activeIntegrationParam(detected *string, integration string) *string {
	if detected != nil {
		return detected
	}
	if integration != "" {
		return &integration
	}
	return nil
}

// ===== trust / policy framing =====

// trustLevel ports _trust_level (FR-010): org-curated vs community.
func trustLevel(verified bool) string {
	if verified {
		return "verified"
	}
	return "community"
}

// trustBadge ports _trust_badge.
func trustBadge(verified bool) string {
	if verified {
		return "[green]✔ verified[/green]"
	}
	return "[yellow]community[/yellow]"
}

// defaultScriptType ports _default_script_type: OS-appropriate default script
// flavor (FR-013).
func defaultScriptType() string {
	if runtime.GOOS == "windows" {
		return "ps"
	}
	return "sh"
}

// ===== init flow =====

// runInit ports _run_init: idempotently scaffold a Spec Kit project here.
//
// DEVIATION (init reuse): Python reuses the `specify init` command callback
// in-process. In the Go port the init flow lives in an unexported RunE closure
// in internal/cli, and importing internal/cli here would form a cli↔commands
// cycle, so init cannot be invoked in-process. Per the task's sanctioned
// fallback we shell out to the same binary — this reuses the real init verbatim
// (byte-exact scaffolding) rather than re-porting it. The flags mirror
// _run_init's kwargs: --here --force --ignore-agent-tools, the OS default
// --script, the resolved --integration, and --offline when requested.
func runInit(integration, scriptType string, offline bool) error {
	exe := os.Args[0]
	args := []string{
		"init",
		"--here",
		"--force",
		"--ignore-agent-tools",
		"--script", scriptType,
		"--integration", integration,
	}
	if offline {
		args = append(args, "--offline")
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return bundler.NewError(fmt.Sprintf(
			"Failed to initialize a Spec Kit project (integration '%s').", integration))
	}
	return nil
}

// resolveInitIntegration ports _resolve_init_integration: explicit override →
// bundle-declared → default (FR-013).
func resolveInitIntegration(override string, manifest *models.BundleManifest) string {
	if override != "" {
		return override
	}
	if manifest != nil && manifest.Integration != nil {
		return manifest.Integration.ID
	}
	return agents.DefaultInitIntegration
}

// ===== catalog stack =====

// buildStack ports _build_stack.
func buildStack(projectRoot string, offline bool) (*services.CatalogStack, error) {
	fetcher := services.MakeCatalogFetcher(!offline)
	return services.CatalogStackLoad(projectRoot, fetcher, userConfigDir())
}

// ===== JSON output =====

// printJSON emits v to stdout as json.dumps(payload, indent=2) + a trailing
// newline (matching print()). JSON is written straight to os.Stdout, never
// through console.Print, so its brackets are not interpreted as Rich markup.
//
// It reuses the tree's ensure_ascii-faithful encoder (see encodeJSONPython)
// rather than encoding/json: Go's stdlib emits raw UTF-8 (Python defaults to
// ensure_ascii=True → \uXXXX with surrogate pairs) and lacks the \b / \f short
// escapes, so its output would diverge byte-for-byte from Python (and from the
// rest of this tree's JSON writes, e.g. lib.DumpJSON). Payloads are built as
// *registrar.OrderedMap so Python dict insertion order is preserved exactly.
func printJSON(v any) error {
	fmt.Fprint(os.Stdout, encodeJSONPython(v)+"\n")
	return nil
}

// componentView ports _manifest_component_view items for the human `info`
// render: "version" is present (nil when unpinned), priority/strategy only when
// set. The --json render builds ordered maps directly (see bundleInfo).
type componentView struct {
	Kind     string
	ID       string
	Version  *string
	Priority *int
	Strategy *string
}

// derefOrNil maps a *string to Python's Optional[str] JSON shape: the string, or
// nil (rendered as null) when the pointer is nil.
func derefOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// --- ensure_ascii JSON encoder ---------------------------------------------
//
// A local copy of internal/bundler/lib's encodeJSONPython family (unexported
// there). It renders json.dumps(payload, indent=2) byte-for-byte: 2-space
// indent, ": " key separator, "," item separator, ensure_ascii=True escaping,
// and \b / \f short escapes. Objects come from *registrar.OrderedMap (insertion
// order); a plain map[string]any (e.g. a catalog entry's `provides`) is rendered
// with keys sorted, matching the tree's encoder.
//
// DEVIATION: Python emits `info --json`'s `provides` in the catalog's insertion
// order. The Go model stores provides as an (unordered) map[string]any, so that
// order is already lost at the model layer; this encoder renders those keys
// sorted (deterministic) rather than in the original order.

func encodeJSONPython(v any) string {
	var b strings.Builder
	encodeJSONValue(&b, v, 0)
	return b.String()
}

func encodeJSONValue(b *strings.Builder, v any, indent int) {
	switch t := v.(type) {
	case *registrar.OrderedMap:
		keys := t.Keys()
		vals := make([]any, len(keys))
		for i, k := range keys {
			vals[i], _ = t.Get(k)
		}
		encodeJSONObject(b, keys, vals, indent)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vals := make([]any, len(keys))
		for i, k := range keys {
			vals[i] = t[k]
		}
		encodeJSONObject(b, keys, vals, indent)
	case []any:
		encodeJSONArray(b, t, indent)
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(encodeJSONString(t))
	case json.Number:
		b.WriteString(string(t))
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(t, 'g', -1, 64))
	default:
		b.WriteString(encodeJSONString(fmt.Sprintf("%v", t)))
	}
}

func encodeJSONObject(b *strings.Builder, keys []string, vals []any, indent int) {
	if len(keys) == 0 {
		b.WriteString("{}")
		return
	}
	b.WriteString("{\n")
	pad := strings.Repeat("  ", indent+1)
	for i, k := range keys {
		b.WriteString(pad)
		b.WriteString(encodeJSONString(k))
		b.WriteString(": ")
		encodeJSONValue(b, vals[i], indent+1)
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("  ", indent))
	b.WriteString("}")
}

func encodeJSONArray(b *strings.Builder, arr []any, indent int) {
	if len(arr) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteString("[\n")
	pad := strings.Repeat("  ", indent+1)
	for i, item := range arr {
		b.WriteString(pad)
		encodeJSONValue(b, item, indent+1)
		if i < len(arr)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("  ", indent))
	b.WriteString("]")
}

// encodeJSONString escapes a string the way Python's json encoder does with the
// default ensure_ascii=True: short escapes for common control chars, \u00xx for
// other control chars, \uXXXX (with surrogate pairs) for non-ASCII, and no
// escaping of '/', '<', '>' or '&'.
func encodeJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(&b, `\u%04x`, r)
			case r < 0x7f:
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

// ===== component views / formatting =====

// manifestComponentView ports _manifest_component_view.
func manifestComponentView(manifest *models.BundleManifest) []componentView {
	view := []componentView{}
	if manifest == nil {
		return view
	}
	for _, c := range manifest.Components() {
		view = append(view, componentView{
			Kind:     c.Kind,
			ID:       c.ID,
			Version:  c.Version,
			Priority: c.Priority,
			Strategy: c.Strategy,
		})
	}
	return view
}

// formatComponent ports _format_component.
func formatComponent(item componentView) string {
	label := item.ID
	if item.Version != nil && *item.Version != "" {
		label = fmt.Sprintf("%s v%s", item.ID, *item.Version)
	}
	var extras []string
	if item.Priority != nil {
		extras = append(extras, fmt.Sprintf("priority=%d", *item.Priority))
	}
	if item.Strategy != nil {
		extras = append(extras, "strategy="+*item.Strategy)
	}
	if len(extras) > 0 {
		label += " (" + strings.Join(extras, ", ") + ")"
	}
	return label
}

// numTruthy mirrors Python truthiness for a catalog `provides` count value
// (json.Number after UseNumber decoding, or an int default).
func numTruthy(v any) bool {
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
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i != 0
		}
		if f, err := t.Float64(); err == nil {
			return f != 0
		}
		s := t.String()
		return s != "" && s != "0"
	default:
		return true
	}
}

// numStr renders a `provides` count the way Python's f-string would.
func numStr(v any) string { return fmt.Sprintf("%v", v) }

// ===== overlaps =====

// bundleOverlaps ports _bundle_overlaps: informational overlaps between a
// manifest and installed bundles. offline is accepted for signature parity with
// Python (unused there too).
func bundleOverlaps(projectRoot string, manifest *models.BundleManifest, offline bool) []string {
	if manifest == nil {
		return nil
	}
	records, err := models.LoadRecords(projectRoot)
	if err != nil {
		return []string{}
	}
	report := services.DetectConflicts(manifest, activeIntegrationPtr(projectRoot), records)
	return report.Overlaps
}

// ===== local + remote manifest resolution =====

var windowsDriveRE = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// localManifestSource ports _local_manifest_source: return a BundleManifest if
// arg points at a local bundle (.zip artifact, bundle directory, or bundle.yml),
// or (nil, nil) when arg is not an existing path so callers fall back to
// catalog-stack resolution by bundle id.
func localManifestSource(arg string) (*models.BundleManifest, error) {
	candidate := expandUser(arg)
	if !exists(candidate) {
		return nil, nil
	}

	if isDir(candidate) {
		manifestPath := filepath.Join(candidate, "bundle.yml")
		if !exists(manifestPath) {
			return nil, bundler.NewError(fmt.Sprintf("No bundle.yml found in '%s'.", candidate))
		}
		return models.BundleManifestFromFile(manifestPath)
	}

	// Path.suffix is case-sensitive; match it (".zip", not ".ZIP").
	ext := filepath.Ext(candidate)
	if ext == ".zip" {
		return manifestFromZip(candidate)
	}

	if filepath.Base(candidate) == "bundle.yml" || ext == ".yml" || ext == ".yaml" {
		return models.BundleManifestFromFile(candidate)
	}

	return nil, bundler.NewError(fmt.Sprintf(
		"'%s' is not a recognised bundle source (.zip artifact, bundle directory, or bundle.yml).",
		candidate))
}

// manifestFromZip extracts bundle.yml from a .zip artifact and parses it.
func manifestFromZip(candidate string) (*models.BundleManifest, error) {
	zr, err := zip.OpenReader(candidate)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "bundle.yml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		return manifestFromYAMLBytes(raw)
	}
	return nil, bundler.NewError(fmt.Sprintf("Artifact '%s' does not contain a bundle.yml.", candidate))
}

// manifestFromYAMLBytes parses in-memory YAML bytes into a BundleManifest.
//
// DEVIATION: Python does yaml.safe_load(bytes) then BundleManifest.from_dict.
// To reuse the exact decoding shape that BundleManifestFromFile expects
// (lib.LoadYAML output), the bytes are written to a temp file and loaded via
// from_file, then SourcePath is cleared to match from_dict (which leaves it
// None). The resulting manifest is identical.
func manifestFromYAMLBytes(raw []byte) (*models.BundleManifest, error) {
	tmp, err := os.CreateTemp("", "speckit-bundle-*.yml")
	if err != nil {
		return nil, err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	manifest, err := models.BundleManifestFromFile(name)
	if err != nil {
		return nil, err
	}
	manifest.SourcePath = nil
	return manifest, nil
}

// resolveManifestPath ports _resolve_manifest_path.
func resolveManifestPath(path string) (string, error) {
	target := absClean(pathOr(path, cwd()))
	if isDir(target) {
		target = filepath.Join(target, "bundle.yml")
	}
	if !exists(target) {
		return "", bundler.NewError(fmt.Sprintf("No bundle.yml found at '%s'.", target))
	}
	return target, nil
}

// downloadManifest ports _download_manifest: resolve a bundle's manifest from
// its catalog download_url.
func downloadManifest(resolved *services.ResolvedBundle, offline bool) (*models.BundleManifest, error) {
	url := resolved.Entry.DownloadURL
	if url == "" {
		return nil, bundler.NewError(fmt.Sprintf(
			"Catalog entry '%s' has no download_url; cannot resolve its manifest.",
			resolved.Entry.ID))
	}
	parsed, _ := neturl.Parse(url)
	scheme := ""
	if parsed != nil {
		scheme = strings.ToLower(parsed.Scheme)
	}

	// A Windows absolute path like C:\bundle.yml parses with a single-letter
	// scheme; treat it as a local file, not a URL scheme.
	if scheme == "" || scheme == "file" || windowsDriveRE.MatchString(url) {
		local := url
		if scheme == "file" && parsed != nil {
			local = parsed.Path
		}
		manifest, err := localManifestSource(local)
		if err != nil {
			return nil, err
		}
		if manifest == nil {
			return nil, bundler.NewError(fmt.Sprintf("Bundle manifest not found: %s", local))
		}
		return manifest, nil
	}

	if scheme == "http" || scheme == "https" {
		if offline {
			return nil, bundler.NewError(fmt.Sprintf(
				"Network access disabled; cannot download bundle '%s' from %s.",
				resolved.Entry.ID, url))
		}
		return downloadRemoteManifest(resolved.Entry.ID, url)
	}

	return nil, bundler.NewError(fmt.Sprintf(
		"Unsupported download_url scheme for bundle '%s': %s", resolved.Entry.ID, url))
}

// requireHTTPS ports _require_https.
func requireHTTPS(label, rawurl string) error {
	parsed, err := neturl.Parse(rawurl)
	if err != nil || parsed == nil {
		parsed = &neturl.URL{}
	}
	host := parsed.Hostname()
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLocalhost) {
		return bundler.NewError(fmt.Sprintf("Refusing to download %s over non-HTTPS URL: %s", label, rawurl))
	}
	if host == "" {
		return bundler.NewError(fmt.Sprintf("Refusing to download %s from URL with no host: %s", label, rawurl))
	}
	return nil
}

// downloadRemoteManifest ports _download_remote_manifest: fetch a remote bundle
// artifact over HTTPS (via the shared authenticated, redirect-validated client)
// and extract its manifest.
func downloadRemoteManifest(entryID, url string) (*models.BundleManifest, error) {
	label := fmt.Sprintf("bundle '%s'", entryID)
	validateRedirect := func(_oldURL, newURL string) error {
		return requireHTTPS(label, newURL)
	}
	if err := requireHTTPS(label, url); err != nil {
		return nil, err
	}
	resp, err := authentication.OpenURL(url, 30, nil, validateRedirect)
	if err != nil {
		var be *bundler.BundlerError
		if errors.As(err, &be) {
			return nil, err
		}
		return nil, bundler.NewError(fmt.Sprintf("Failed to download %s from %s: %s", label, url, err))
	}
	defer resp.Close()
	if err := requireHTTPS(label, resp.GetURL()); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp)
	if err != nil {
		return nil, bundler.NewError(fmt.Sprintf("Failed to download %s from %s: %s", label, url, err))
	}

	// A .zip artifact is written to a temp file and parsed via the local-source
	// path (which extracts bundle.yml); any other payload is treated as YAML.
	if strings.HasSuffix(strings.ToLower(url), ".zip") {
		tmp, err := os.CreateTemp("", "speckit-bundle-*.zip")
		if err != nil {
			return nil, err
		}
		name := tmp.Name()
		defer os.Remove(name)
		if _, err := tmp.Write(raw); err != nil {
			tmp.Close()
			return nil, err
		}
		if err := tmp.Close(); err != nil {
			return nil, err
		}
		manifest, err := localManifestSource(name)
		if err != nil {
			return nil, err
		}
		if manifest == nil {
			return nil, bundler.NewError(fmt.Sprintf("Downloaded artifact for %s is not a valid bundle.", label))
		}
		return manifest, nil
	}

	return manifestFromYAMLBytes(raw)
}

// ===== Consume commands =====

// bundleSearch ports bundle_search.
func bundleSearch(query string, offline, asJSON bool) error {
	stack, err := buildStack(projectRootOrCwd(), offline)
	if err != nil {
		return failIfBundler(err)
	}
	results, err := stack.Search(query)
	if err != nil {
		return failIfBundler(err)
	}

	if asJSON {
		payload := make([]any, 0, len(results))
		for _, r := range results {
			item := registrar.NewOrderedMap()
			item.Set("id", r.Entry.ID)
			item.Set("name", r.Entry.Name)
			item.Set("role", r.Entry.Role)
			item.Set("version", r.Entry.Version)
			item.Set("description", r.Entry.Description)
			item.Set("source", r.Source.ID)
			item.Set("install_policy", string(r.Source.InstallPolicy))
			item.Set("verified", r.Entry.Verified)
			item.Set("trust", trustLevel(r.Entry.Verified))
			payload = append(payload, item)
		}
		return printJSON(payload)
	}

	if len(results) == 0 {
		console.Print("[yellow]No matching bundles found.[/yellow]")
		return nil
	}

	console.Print("\n[bold cyan]Bundles:[/bold cyan]\n")
	for _, r := range results {
		policy := ""
		if !r.Source.InstallAllowed() {
			policy = "[dim](discovery-only)[/dim]"
		}
		console.Print(fmt.Sprintf("  [bold]%s[/bold] v%s — %s [dim](%s)[/dim] %s %s",
			r.Entry.ID, r.Entry.Version, r.Entry.Name, r.Entry.Role, trustBadge(r.Entry.Verified), policy))
		console.Print(fmt.Sprintf("    %s", r.Entry.Description))
		console.Print(fmt.Sprintf("    [dim]source: %s[/dim]", r.Source.ID))
	}
	return nil
}

// bundleInfo ports bundle_info.
func bundleInfo(bundleID string, offline, asJSON bool) error {
	projectRoot := projectRootOrCwd()
	stack, err := buildStack(projectRoot, offline)
	if err != nil {
		return failIfBundler(err)
	}
	resolved, err := stack.Resolve(bundleID)
	if err != nil {
		return failIfBundler(err)
	}
	manifest, err := downloadManifest(resolved, offline)
	if err != nil {
		return failIfBundler(err)
	}

	overlaps := bundleOverlaps(projectRoot, manifest, offline)
	components := manifestComponentView(manifest)
	entry := resolved.Entry

	if asJSON {
		requires := registrar.NewOrderedMap()
		requires.Set("speckit_version", entry.RequiresSpeckitVersion)

		componentsJSON := make([]any, 0, len(components))
		for _, c := range components {
			cm := registrar.NewOrderedMap()
			cm.Set("kind", c.Kind)
			cm.Set("id", c.ID)
			cm.Set("version", derefOrNil(c.Version))
			if c.Priority != nil {
				cm.Set("priority", *c.Priority)
			}
			if c.Strategy != nil {
				cm.Set("strategy", *c.Strategy)
			}
			componentsJSON = append(componentsJSON, cm)
		}

		overlapsJSON := make([]any, 0, len(overlaps))
		for _, o := range overlaps {
			overlapsJSON = append(overlapsJSON, o)
		}

		var integration any
		if manifest != nil && manifest.Integration != nil {
			integration = manifest.Integration.ID
		}

		payload := registrar.NewOrderedMap()
		payload.Set("id", entry.ID)
		payload.Set("name", entry.Name)
		payload.Set("version", entry.Version)
		payload.Set("role", entry.Role)
		payload.Set("description", entry.Description)
		payload.Set("author", entry.Author)
		payload.Set("license", entry.License)
		payload.Set("source", resolved.Source.ID)
		payload.Set("install_policy", string(resolved.Source.InstallPolicy))
		payload.Set("provides", entry.Provides)
		payload.Set("requires", requires)
		payload.Set("verified", entry.Verified)
		payload.Set("trust", trustLevel(entry.Verified))
		payload.Set("integration", integration)
		payload.Set("components", componentsJSON)
		payload.Set("overlaps", overlapsJSON)
		return printJSON(payload)
	}

	console.Print(fmt.Sprintf("\n[bold cyan]%s[/bold cyan] v%s — %s", entry.ID, entry.Version, entry.Name))
	console.Print(fmt.Sprintf("  Role: %s", entry.Role))
	console.Print(fmt.Sprintf("  %s", entry.Description))
	console.Print(fmt.Sprintf("  Author: %s   License: %s", entry.Author, entry.License))
	console.Print(fmt.Sprintf("  Source: %s (%s)", resolved.Source.ID, string(resolved.Source.InstallPolicy)))
	console.Print(fmt.Sprintf("  Trust: %s", trustBadge(entry.Verified)))
	if entry.RequiresSpeckitVersion != "" {
		console.Print(fmt.Sprintf("  Requires Spec Kit: %s", entry.RequiresSpeckitVersion))
	}
	if manifest != nil && manifest.Integration != nil {
		console.Print(fmt.Sprintf("  Integration: %s", manifest.Integration.ID))
	}

	if len(components) > 0 {
		console.Print("\n  [bold]Components[/bold] (added on install):")
		for _, kind := range []string{"extensions", "presets", "steps", "workflows"} {
			var items []componentView
			for _, c := range components {
				if c.Kind == kind {
					items = append(items, c)
				}
			}
			if len(items) == 0 {
				continue
			}
			console.Print(fmt.Sprintf("    [bold]%s:[/bold]", kind))
			for _, item := range items {
				console.Print(fmt.Sprintf("      - %s", formatComponent(item)))
			}
		}
	} else {
		console.Print("\n  [bold]Provides:[/bold]")
		for _, kind := range []string{"extensions", "presets", "steps", "workflows"} {
			var count any = 0
			if raw, ok := entry.Provides[kind]; ok {
				count = raw
			}
			if numTruthy(count) {
				console.Print(fmt.Sprintf("    %s: %s", kind, numStr(count)))
			}
		}
	}

	if len(overlaps) > 0 {
		console.Print("\n  [yellow]Overlaps with already-installed bundles:[/yellow]")
		for _, overlap := range overlaps {
			console.Print(fmt.Sprintf("    [yellow]-[/yellow] %s", overlap))
		}
	}

	if !resolved.Source.InstallAllowed() {
		console.Print("\n  [yellow]This source is discovery-only; the bundle cannot be installed from here.[/yellow]")
	}
	return nil
}

// bundleList ports bundle_list.
func bundleList(asJSON bool) error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	records, err := models.LoadRecords(projectRoot)
	if err != nil {
		return failIfBundler(err)
	}

	if asJSON {
		out := make([]any, 0, len(records))
		for _, r := range records {
			comps := make([]any, 0, len(r.ContributedComponents))
			for _, c := range r.ContributedComponents {
				cm := registrar.NewOrderedMap()
				cm.Set("kind", c.Kind)
				cm.Set("id", c.ID)
				if c.Version != nil {
					cm.Set("version", *c.Version)
				}
				if c.Source != nil {
					cm.Set("source", *c.Source)
				}
				if c.Priority != nil {
					cm.Set("priority", *c.Priority)
				}
				if c.Strategy != nil {
					cm.Set("strategy", *c.Strategy)
				}
				comps = append(comps, cm)
			}
			rec := registrar.NewOrderedMap()
			rec.Set("bundle_id", r.BundleID)
			rec.Set("version", r.Version)
			rec.Set("installed_at", r.InstalledAt)
			rec.Set("contributed_components", comps)
			out = append(out, rec)
		}
		return printJSON(out)
	}

	if len(records) == 0 {
		console.Print("[yellow]No bundles installed.[/yellow]")
		console.Print("\nInstall one with: [cyan]specify bundle install <id>[/cyan]")
		return nil
	}

	console.Print("\n[bold cyan]Installed bundles:[/bold cyan]\n")
	for _, record := range records {
		console.Print(fmt.Sprintf("  [bold]%s[/bold] v%s [dim](%d components, installed %s)[/dim]",
			record.BundleID, record.Version, len(record.ContributedComponents), record.InstalledAt))
	}
	return nil
}

// bundleInstall ports bundle_install.
func bundleInstall(bundleID, integration string, offline bool) error {
	projectRoot, hasProject := bundlerlib.FindProjectRoot("")

	var manifest *models.BundleManifest
	localManifest, err := localManifestSource(bundleID)
	if err != nil {
		return failIfBundler(err)
	}
	if localManifest != nil {
		manifest = localManifest
	} else {
		root := projectRoot
		if !hasProject {
			root = cwd()
		}
		stack, err := buildStack(root, offline)
		if err != nil {
			return failIfBundler(err)
		}
		resolved, err := stack.Resolve(bundleID)
		if err != nil {
			return failIfBundler(err)
		}
		if !resolved.Source.InstallAllowed() {
			return fail(fmt.Sprintf(
				"Bundle '%s' resolves only from a discovery-only source ('%s'); it cannot be installed from there.",
				bundleID, resolved.Source.ID))
		}
		manifest, err = downloadManifest(resolved, offline)
		if err != nil {
			return failIfBundler(err)
		}
	}

	if !hasProject {
		initIntegration := resolveInitIntegration(integration, manifest)
		console.Print(fmt.Sprintf(
			"[cyan]No Spec Kit project here; initializing with integration '%s'…[/cyan]", initIntegration))
		if err := runInit(initIntegration, defaultScriptType(), offline); err != nil {
			return failIfBundler(err)
		}
		projectRoot, err = bundlerlib.RequireProjectRoot("")
		if err != nil {
			return failIfBundler(err)
		}
	}

	for _, overlap := range bundleOverlaps(projectRoot, manifest, offline) {
		console.Print(fmt.Sprintf("[yellow]![/yellow] %s", overlap))
	}

	// For an already-initialized project the recorded active integration is
	// authoritative — an explicit --integration must not bypass the FR-019
	// integration-clash guard. The override only selects the integration at init
	// time (handled above) or confirms the target when the active integration
	// cannot be determined.
	detected := activeIntegrationPtr(projectRoot)
	plan, err := services.ResolveInstallPlan(
		manifest,
		version.Get(),
		activeIntegrationParam(detected, integration),
		integration != "" && detected == nil,
		true,
	)
	if err != nil {
		return failIfBundler(err)
	}
	for _, warning := range plan.Warnings {
		console.Print(fmt.Sprintf("[yellow]![/yellow] %s", warning))
	}

	result, err := services.InstallBundle(
		projectRoot, plan, services.NewDefaultPrimitiveInstaller(!offline), manifest, false)
	if err != nil {
		return failIfBundler(err)
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Installed '%s' (%d added, %d already present).",
		result.BundleID, len(result.Installed), len(result.Skipped)))
	return nil
}

// bundleUpdate ports bundle_update.
func bundleUpdate(bundleID string, allBundles bool, integration string, offline bool) error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	records, err := models.LoadRecords(projectRoot)
	if err != nil {
		return failIfBundler(err)
	}
	if !allBundles && bundleID == "" {
		return fail("Specify a bundle id or use --all.")
	}
	var targets []string
	if allBundles {
		for _, r := range records {
			targets = append(targets, r.BundleID)
		}
	} else {
		targets = []string{bundleID}
	}
	if len(targets) == 0 {
		console.Print("[yellow]No installed bundles to update.[/yellow]")
		return nil
	}

	stack, err := buildStack(projectRoot, offline)
	if err != nil {
		return failIfBundler(err)
	}
	installer := services.NewDefaultPrimitiveInstaller(!offline)
	for _, target := range targets {
		installed := false
		for _, r := range records {
			if r.BundleID == target {
				installed = true
				break
			}
		}
		if !installed {
			return fail(fmt.Sprintf("Bundle '%s' is not installed.", target))
		}
		resolved, err := stack.Resolve(target)
		if err != nil {
			return failIfBundler(err)
		}
		if !resolved.Source.InstallAllowed() {
			return fail(fmt.Sprintf(
				"Bundle '%s' resolves only from a discovery-only source ('%s'); it cannot be updated from there. "+
					"Update requires an install-allowed source (FR-025).",
				target, resolved.Source.ID))
		}
		manifest, err := downloadManifest(resolved, offline)
		if err != nil {
			return failIfBundler(err)
		}
		detected := activeIntegrationPtr(projectRoot)
		plan, err := services.ResolveInstallPlan(
			manifest,
			version.Get(),
			activeIntegrationParam(detected, integration),
			integration != "" && detected == nil,
			true,
		)
		if err != nil {
			return failIfBundler(err)
		}
		if _, err := services.InstallBundle(projectRoot, plan, installer, manifest, true); err != nil {
			return failIfBundler(err)
		}
		console.Print(fmt.Sprintf("[green]✓[/green] Updated '%s' to v%s.", target, plan.Version))
	}
	return nil
}

// bundleRemove ports bundle_remove.
func bundleRemove(bundleID string) error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	result, err := services.RemoveBundle(projectRoot, bundleID, services.NewDefaultPrimitiveInstaller(true))
	if err != nil {
		return failIfBundler(err)
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Removed '%s' (%d uninstalled, %d kept for other bundles).",
		result.BundleID, len(result.Uninstalled), len(result.Skipped)))
	return nil
}

// ===== Author commands =====

// bundleValidate ports bundle_validate.
func bundleValidate(path string, offline bool) error {
	manifestPath, err := resolveManifestPath(path)
	if err != nil {
		return failIfBundler(err)
	}
	manifest, err := models.BundleManifestFromFile(manifestPath)
	if err != nil {
		return failIfBundler(err)
	}
	refRoot := cwd()
	if r, ok := bundlerlib.FindProjectRoot(filepath.Dir(manifestPath)); ok {
		refRoot = r
	}
	var refWarnings []string
	checker := services.MakeReferenceChecker(refRoot, !offline, &refWarnings)
	report := services.ValidateManifest(manifest, checker)
	report.Warnings = append(report.Warnings, refWarnings...)

	for _, warning := range report.Warnings {
		console.Print(fmt.Sprintf("[yellow]![/yellow] %s", warning))
	}
	if !report.OK() {
		console.Print("[red]Manifest is invalid:[/red]")
		for _, e := range report.Errors {
			console.Print(fmt.Sprintf("  [red]-[/red] %s", e))
		}
		return exit(1)
	}
	console.Print(fmt.Sprintf("[green]✓[/green] %s is well-formed and valid.", manifest.Bundle.ID))
	return nil
}

// bundleBuild ports bundle_build.
func bundleBuild(path, output string) error {
	bundleDir := absClean(pathOr(path, cwd()))
	if isFile(bundleDir) {
		bundleDir = filepath.Dir(bundleDir)
	}
	result, err := services.BuildBundle(bundleDir, output)
	if err != nil {
		return failIfBundler(err)
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Built %s (%d files) → %s",
		filepath.Base(result.ArtifactPath), result.FileCount, result.ArtifactPath))
	return nil
}

// bundleInit ports bundle_init.
func bundleInit(bundle, integration string, offline bool) error {
	projectRoot, hasProject := bundlerlib.FindProjectRoot("")
	if !hasProject {
		initIntegration := resolveInitIntegration(integration, nil)
		console.Print(fmt.Sprintf(
			"[cyan]Initializing a Spec Kit project with integration '%s'…[/cyan]", initIntegration))
		if err := runInit(initIntegration, defaultScriptType(), offline); err != nil {
			return failIfBundler(err)
		}
		var err error
		projectRoot, err = bundlerlib.RequireProjectRoot("")
		if err != nil {
			return failIfBundler(err)
		}
	}

	console.Print(fmt.Sprintf("[green]✓[/green] Spec Kit project ready at %s.", projectRoot))
	if bundle != "" {
		return bundleInstall(bundle, integration, offline)
	}
	return nil
}

// ===== Catalog management commands =====

// catalogList ports catalog_list.
func catalogList() error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	sources, err := models.LoadSourceStack(projectRoot, userConfigDir())
	if err != nil {
		return failIfBundler(err)
	}

	console.Print("\n[bold cyan]Catalog stack[/bold cyan] (highest precedence first):\n")
	onlyBuiltin := true
	for _, s := range sources {
		if s.Scope != models.ScopeBuiltin {
			onlyBuiltin = false
		}
	}
	for _, source := range sources {
		console.Print(fmt.Sprintf("  [bold]%s[/bold]  priority=%d  policy=%s  scope=%s",
			source.ID, source.Priority, string(source.InstallPolicy), string(source.Scope)))
		console.Print(fmt.Sprintf("    [dim]%s[/dim]", source.URL))
	}
	if onlyBuiltin {
		console.Print("\n[dim]Using the built-in default stack.[/dim]")
	}
	return nil
}

// catalogAdd ports catalog_add.
func catalogAdd(url, policy string, priority int, sourceID string) error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	source, err := catalogconfig.AddSource(projectRoot, url, policy, priority, sourceID)
	if err != nil {
		return failIfBundler(err)
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Added catalog '%s' (priority %d, %s).",
		source.ID, source.Priority, string(source.InstallPolicy)))
	return nil
}

// catalogRemove ports catalog_remove.
func catalogRemove(idOrURL string) error {
	projectRoot, err := bundlerlib.RequireProjectRoot("")
	if err != nil {
		return failIfBundler(err)
	}
	removed, err := catalogconfig.RemoveSource(projectRoot, idOrURL)
	if err != nil {
		return failIfBundler(err)
	}
	console.Print(fmt.Sprintf("[green]✓[/green] Removed catalog source '%s'.", removed))
	return nil
}

// ===== command tree =====

// NewBundleCommand builds the full `bundle` command group, mirroring the Python
// Typer bundle_app (with its nested `catalog` group) registered in
// src/specify_cli/commands/bundle/__init__.py. It exposes
// search / info / list / install / update / remove / validate / build / init and
// the catalog {list,add,remove} subtree, matching every Python subcommand name,
// flag, help string, trust badge, and user-visible output line.
func NewBundleCommand() *cobra.Command {
	bundleCmd := &cobra.Command{
		Use:           "bundle",
		Short:         "Discover, install, and author Spec Kit bundles",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// bundle search
	{
		var offline bool
		var asJSON bool
		cmd := &cobra.Command{
			Use:   "search [query]",
			Short: "List matching bundles across the active catalog stack.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleSearch(firstArg(args), offline, asJSON)
			},
		}
		cmd.Flags().BoolVar(&offline, "offline", false, "Do not access the network")
		cmd.Flags().BoolVar(&asJSON, "json", false, "Emit JSON to stdout")
		bundleCmd.AddCommand(cmd)
	}

	// bundle info
	{
		var offline bool
		var asJSON bool
		cmd := &cobra.Command{
			Use:   "info <bundle_id>",
			Short: "Show full metadata and the fully expanded component set (== what install adds).",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleInfo(args[0], offline, asJSON)
			},
		}
		cmd.Flags().BoolVar(&offline, "offline", false, "Do not access the network")
		cmd.Flags().BoolVar(&asJSON, "json", false, "Emit JSON to stdout")
		bundleCmd.AddCommand(cmd)
	}

	// bundle list
	{
		var asJSON bool
		cmd := &cobra.Command{
			Use:   "list",
			Short: "List bundles currently installed in the project with versions.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleList(asJSON)
			},
		}
		cmd.Flags().BoolVar(&asJSON, "json", false, "Emit JSON to stdout")
		bundleCmd.AddCommand(cmd)
	}

	// bundle install
	{
		var integration string
		var offline bool
		cmd := &cobra.Command{
			Use:   "install <bundle_id>",
			Short: "Install a bundle's full component set through each primitive's machinery.",
			Long: `Install a bundle's full component set through each primitive's machinery.

` + "``bundle_id``" + ` may be a catalog bundle id, or a local path to a built
artifact (` + "``.zip``" + `), a bundle directory, or a ` + "``bundle.yml``" + ` file. Local
sources install directly without consulting the catalog stack.`,
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleInstall(args[0], integration, offline)
			},
		}
		cmd.Flags().StringVar(&integration, "integration", "", "Override integration")
		cmd.Flags().BoolVar(&offline, "offline", false, "Do not access the network")
		bundleCmd.AddCommand(cmd)
	}

	// bundle update
	{
		var allBundles bool
		var integration string
		var offline bool
		cmd := &cobra.Command{
			Use:   "update [bundle_id]",
			Short: "Re-resolve and refresh a bundle's components via each primitive's update path.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleUpdate(firstArg(args), allBundles, integration, offline)
			},
		}
		cmd.Flags().BoolVar(&allBundles, "all", false, "Update every installed bundle")
		cmd.Flags().StringVar(&integration, "integration", "", "Override integration")
		cmd.Flags().BoolVar(&offline, "offline", false, "Do not access the network")
		bundleCmd.AddCommand(cmd)
	}

	// bundle remove
	{
		cmd := &cobra.Command{
			Use:   "remove <bundle_id>",
			Short: "Uninstall only the components this bundle contributed (no collateral removals).",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleRemove(args[0])
			},
		}
		bundleCmd.AddCommand(cmd)
	}

	// bundle validate
	{
		var path string
		var offline bool
		cmd := &cobra.Command{
			Use:   "validate",
			Short: "Report whether the manifest is well-formed and references resolve.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleValidate(path, offline)
			},
		}
		cmd.Flags().StringVar(&path, "path", "", "Bundle directory or bundle.yml (default: cwd)")
		cmd.Flags().BoolVar(&offline, "offline", false,
			"Do not access catalogs; verify references against bundled/installed only")
		bundleCmd.AddCommand(cmd)
	}

	// bundle build
	{
		var path string
		var output string
		cmd := &cobra.Command{
			Use:   "build",
			Short: "Produce a single versioned distributable artifact (.zip).",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleBuild(path, output)
			},
		}
		cmd.Flags().StringVar(&path, "path", "", "Bundle directory (default: cwd)")
		cmd.Flags().StringVar(&output, "output", "", "Output directory for the artifact")
		bundleCmd.AddCommand(cmd)
	}

	// bundle init
	{
		var integration string
		var offline bool
		cmd := &cobra.Command{
			Use:   "init [bundle]",
			Short: "Ensure the project is initialized (idempotent), then optionally install a bundle.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return bundleInit(firstArg(args), integration, offline)
			},
		}
		cmd.Flags().StringVar(&integration, "integration", "", "Integration override")
		cmd.Flags().BoolVar(&offline, "offline", false, "Do not access the network")
		bundleCmd.AddCommand(cmd)
	}

	bundleCmd.AddCommand(newCatalogCommand())
	return bundleCmd
}

// newCatalogCommand builds the nested `bundle catalog` group.
func newCatalogCommand() *cobra.Command {
	catalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage bundle catalog sources",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// catalog list
	{
		cmd := &cobra.Command{
			Use:   "list",
			Short: "Print the active, priority-ordered catalog stack with scope and policy.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return catalogList()
			},
		}
		catalogCmd.AddCommand(cmd)
	}

	// catalog add
	{
		var policy string
		var priority int
		var sourceID string
		cmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Register a project-scoped catalog source and persist it.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return catalogAdd(args[0], policy, priority, sourceID)
			},
		}
		cmd.Flags().StringVar(&policy, "policy", "install-allowed", "install-allowed | discovery-only")
		cmd.Flags().IntVar(&priority, "priority", 10, "Source priority (lower = higher)")
		cmd.Flags().StringVar(&sourceID, "id", "", "Explicit source id")
		catalogCmd.AddCommand(cmd)
	}

	// catalog remove
	{
		cmd := &cobra.Command{
			Use:   "remove <id_or_url>",
			Short: "Remove a project-scoped catalog source (built-in defaults can't be deleted).",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return catalogRemove(args[0])
			},
		}
		catalogCmd.AddCommand(cmd)
	}

	return catalogCmd
}
