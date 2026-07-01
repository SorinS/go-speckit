// Package sharedinfra ports src/specify_cli/shared_infra.py — the shared Spec
// Kit infrastructure installer.
//
// It installs .specify/scripts/<variant> and .specify/templates/ from the
// embedded core_pack, processes __SPECKIT_COMMAND_<NAME>__ / format_speckit_command
// placeholders via the active integration's invoke separator, manages the SHARED
// speckit.manifest.json (distinct from per-integration manifests), and refreshes
// managed templates with a hash-based overwrite policy (force / refresh_managed /
// add-missing).
//
// Adaptation notes (Go vs. Python), documented for faithfulness:
//
//   - The Python helpers shared_templates_source / shared_scripts_source select a
//     source directory from a core_pack Path or a repo_root checkout. In Go the
//     assets live in an embedded fs.FS (internal/assets.CorePack()), so those
//     helpers become reads against that FS and the core_pack / repo_root
//     parameters are dropped.
//   - Python copies scripts preserving `src_path.stat().st_mode & 0o777`. Every
//     bundled script in the source tree is 0o644, and Go's embed.FS discards the
//     real mode (reporting a fixed 0o444), so scripts are written with the known
//     source mode 0o644 to match the Python output byte-for-byte.
//   - Python's iterdir()/rglob() visit entries in OS order (non-deterministic).
//     Go uses sorted fs.ReadDir / fs.WalkDir, which only affects the order in
//     which genuinely-new files are appended to the manifest and listed in
//     warnings within a single run; existing manifest keys keep their loaded
//     order via in-place update.
//   - The Python functions receive a `console` object; here output goes through
//     internal/console.Print (Rich-style markup, styled only on a TTY).
package sharedinfra

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
)

// defaultDirContext is the default `context` label used by the safe-directory
// helpers (mirrors the Python default argument).
const defaultDirContext = "shared infrastructure directory"

// scriptSourceMode is the permission bits shared scripts are written with. See
// the package doc "Adaptation notes" for why this is a constant 0o644 rather
// than the (mode-less) embedded FS entry.
const scriptSourceMode fs.FileMode = 0o644

// _SHA256_HEX_RE: exactly 64 lowercase hex characters.
var sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// SymlinkedSharedPathError is raised when a shared infrastructure path or an
// ancestor is a symlink. Ports SymlinkedSharedPathError (a ValueError subclass).
//
// It is distinct from other unsafe-path errors so callers can preserve symlinked
// destinations as customizations while still letting genuine safety errors (path
// escape, not-a-directory) propagate and abort the operation.
type SymlinkedSharedPathError struct{ Msg string }

func (e *SymlinkedSharedPathError) Error() string { return e.Msg }

// asSymlinked reports whether err is (or wraps) a *SymlinkedSharedPathError.
func asSymlinked(err error) bool {
	var e *SymlinkedSharedPathError
	return errors.As(err, &e)
}

// -- verify_archive_sha256 ----------------------------------------------------

// VerifyArchiveSHA256 verifies downloaded archive bytes against a
// catalog-declared SHA-256. Ports verify_archive_sha256.
//
// Catalog entries may pin the expected digest of their release archive in a
// "sha256" field (optionally prefixed with "sha256:"). When present, the
// downloaded bytes must match before they are written to disk. Entries without a
// declared digest (expected == nil) are accepted unchanged.
//
// The Python `error_cls: type[Exception]` becomes newErr, a constructor the
// caller supplies to wrap the failure message in its own error type (e.g.
// ExtensionError). The comparison uses crypto/hmac.Equal, the direct analog of
// Python's hmac.compare_digest (constant-time over fixed-length hex digests).
func VerifyArchiveSHA256(data []byte, expected *string, name string, newErr func(string) error) error {
	// Skip only when no digest is declared at all (nil). A declared but
	// empty/blank value is an authoring error, not an opt-out: let it fall
	// through to the format check below so it is rejected.
	if expected == nil {
		// logger.debug elided (no logging is configured for the CLI).
		return nil
	}
	// Strip only a literal "sha256:" algorithm prefix (case-insensitive). Any
	// other prefix is part of the value and must not be silently dropped.
	raw := strings.TrimSpace(*expected)
	if len(raw) >= 7 && strings.ToLower(raw[:7]) == "sha256:" {
		raw = strings.TrimSpace(raw[7:])
	}
	expectedHex := strings.ToLower(raw)
	if !sha256HexRe.MatchString(expectedHex) {
		return newErr(fmt.Sprintf(
			"Invalid sha256 declared for %s: expected 64 hexadecimal "+
				"characters (optionally prefixed with 'sha256:'), got %s.",
			pyRepr(name), pyRepr(*expected)))
	}
	sum := sha256.Sum256(data)
	actualHex := hex.EncodeToString(sum[:])
	if !hmac.Equal([]byte(actualHex), []byte(expectedHex)) {
		return newErr(fmt.Sprintf(
			"Integrity check failed for %s: the catalog declares "+
				"sha256 %s, but the downloaded archive is %s. "+
				"The archive may be corrupted or tampered with.",
			pyRepr(name), expectedHex, actualHex))
	}
	return nil
}

// -- shared manifest ----------------------------------------------------------

// LoadSpeckitManifest loads the shared infrastructure manifest, preserving
// existing entries. Ports load_speckit_manifest.
//
// On a read/parse failure it warns and returns a fresh manifest (previously
// tracked shared files may then be treated as untracked).
func LoadSpeckitManifest(projectPath, version string) *manifest.IntegrationManifest {
	manifestPath := filepath.Join(projectPath, ".specify", "integrations", "speckit.manifest.json")
	if existsFollow(manifestPath) {
		mf, err := manifest.Load("speckit", projectPath, true)
		if err == nil {
			mf.SetVersion(version)
			return mf
		}
		console.Print(fmt.Sprintf(
			"[yellow]Warning:[/yellow] Could not read shared infrastructure "+
				"manifest at %s: %s", manifestPath, err.Error()))
		console.Print(
			"A new shared manifest will be created; previously tracked " +
				"shared files may be treated as untracked.")
	}
	return manifest.New("speckit", projectPath, version, true)
}

// -- safe destination helpers (operate on the real project filesystem) --------

// sharedDestinationLabel ports _shared_destination_label.
func sharedDestinationLabel(projectPath, dest string) string {
	if rel, ok := lexicalRel(dest, projectPath); ok {
		return toSlash(rel)
	}
	return dest
}

// sharedRelativePath ports _shared_relative_path: return dest relative to the
// project root, rejecting escapes.
func sharedRelativePath(projectPath, dest string) (string, error) {
	rel, ok := lexicalRel(dest, projectPath)
	if !ok {
		return "", fmt.Errorf("Shared infrastructure path escapes project root: %s",
			sharedDestinationLabel(projectPath, dest))
	}
	if filepath.IsAbs(rel) || hasDotDot(rel) {
		return "", fmt.Errorf("Shared infrastructure path escapes project root: %s",
			sharedDestinationLabel(projectPath, dest))
	}
	return rel, nil
}

// ensureSafeSharedDirectory ports _ensure_safe_shared_directory: create a shared
// infra directory without following symlinked parents.
func ensureSafeSharedDirectory(projectPath, directory string, create bool, context string) error {
	root := resolvePath(projectPath)
	rel, err := sharedRelativePath(projectPath, directory)
	if err != nil {
		return err
	}
	current := projectPath
	for _, part := range splitParts(rel) {
		current = filepath.Join(current, part)
		label := sharedDestinationLabel(projectPath, current)
		if isSymlink(current) {
			return &SymlinkedSharedPathError{fmt.Sprintf("Refusing to use symlinked %s: %s", context, label)}
		}
		if existsFollow(current) {
			if !isDir(current) {
				return fmt.Errorf("%s path is not a directory: %s", capitalize(context), label)
			}
			if _, ok := lexicalRel(resolvePath(current), root); !ok {
				return fmt.Errorf("%s escapes project root: %s", capitalize(context), label)
			}
			continue
		}
		if !create {
			return fmt.Errorf("%s does not exist: %s", capitalize(context), label)
		}
		if err := os.Mkdir(current, 0o777); err != nil {
			return err
		}
		if isSymlink(current) {
			return &SymlinkedSharedPathError{fmt.Sprintf("Refusing to use symlinked %s: %s", context, label)}
		}
		if _, ok := lexicalRel(resolvePath(current), root); !ok {
			return fmt.Errorf("%s escapes project root: %s", capitalize(context), label)
		}
	}
	return nil
}

// validateSafeSharedDirectory ports _validate_safe_shared_directory: validate
// existing directory parents while allowing missing directories.
func validateSafeSharedDirectory(projectPath, directory string) error {
	root := resolvePath(projectPath)
	rel, err := sharedRelativePath(projectPath, directory)
	if err != nil {
		return err
	}
	current := projectPath
	for _, part := range splitParts(rel) {
		current = filepath.Join(current, part)
		label := sharedDestinationLabel(projectPath, current)
		if isSymlink(current) {
			return &SymlinkedSharedPathError{fmt.Sprintf("Refusing to use symlinked shared infrastructure directory: %s", label)}
		}
		if !existsFollow(current) {
			continue
		}
		if !isDir(current) {
			return fmt.Errorf("Shared infrastructure directory path is not a directory: %s", label)
		}
		if _, ok := lexicalRel(resolvePath(current), root); !ok {
			return fmt.Errorf("Shared infrastructure directory escapes project root: %s", label)
		}
	}
	return nil
}

// ensureSafeSharedDestination ports _ensure_safe_shared_destination: refuse
// shared infra writes that would escape or follow symlinks.
func ensureSafeSharedDestination(projectPath, dest string, parentMustExist bool) error {
	root := resolvePath(projectPath)
	if _, err := sharedRelativePath(projectPath, dest); err != nil {
		return err
	}
	if parentMustExist {
		if err := ensureSafeSharedDirectory(projectPath, filepath.Dir(dest), false, defaultDirContext); err != nil {
			return err
		}
	} else {
		if err := validateSafeSharedDirectory(projectPath, filepath.Dir(dest)); err != nil {
			return err
		}
	}
	label := sharedDestinationLabel(projectPath, dest)
	if isSymlink(dest) {
		return &SymlinkedSharedPathError{fmt.Sprintf("Refusing to overwrite symlinked shared infrastructure path: %s", label)}
	}
	if existsFollow(dest) {
		if _, ok := lexicalRel(resolvePath(dest), root); !ok {
			return fmt.Errorf("Shared infrastructure destination escapes project root: %s", label)
		}
	}
	return nil
}

// EnsureSafeSharedDirectory is the exported entry point used by callers outside
// this package (mirrors the Python usage that imports _ensure_safe_shared_directory
// with its default arguments: create=True, the default directory context).
func EnsureSafeSharedDirectory(projectPath, directory string) error {
	return ensureSafeSharedDirectory(projectPath, directory, true, defaultDirContext)
}

// writeSharedText ports _write_shared_text.
func writeSharedText(projectPath, dest, content string) error {
	return writeSharedBytes(projectPath, dest, []byte(content), 0o644)
}

// writeSharedBytes ports _write_shared_bytes: atomic write via a temp file in
// the destination directory, re-checking the safe-destination invariant on both
// sides of the rename.
func writeSharedBytes(projectPath, dest string, content []byte, mode fs.FileMode) error {
	if err := ensureSafeSharedDestination(projectPath, dest, true); err != nil {
		return err
	}
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// Mirror Python's finally: unlink the temp file if it still exists.
	defer func() {
		if _, e := os.Lstat(tmpName); e == nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	if err := ensureSafeSharedDestination(projectPath, dest, true); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

// -- dynamic command reference rendering --------------------------------------

// Go's regexp (RE2) has no backreferences, so the Python `(['\"]?)...\1` and
// `(['\"])...\1` patterns are expressed as explicit quote alternations. Go's
// default leftmost-first alternation semantics prefer the quoted variants and
// still reject a mismatched-quote input, matching the Python behavior.
var (
	bashFormatCommandRe = regexp.MustCompile(
		`\$\(\s*format_speckit_command\s+(?:'([A-Za-z0-9_.-]+)'|"([A-Za-z0-9_.-]+)"|([A-Za-z0-9_.-]+))(?:\s+[^)]*)?\)`)
	powershellFormatCommandRe = regexp.MustCompile(
		`Format-SpecKitCommand\s+-CommandName\s+(?:'([A-Za-z0-9_.-]+)'|"([A-Za-z0-9_.-]+)")(?:\s+-RepoRoot\s+[^\r\n]+)?`)
)

// formatSpeckitCommand ports _format_speckit_command.
func formatSpeckitCommand(commandName, separator string) string {
	name := strings.TrimLeft(strings.TrimSpace(commandName), "/")
	if strings.HasPrefix(name, "speckit.") {
		name = name[len("speckit."):]
	} else if strings.HasPrefix(name, "speckit-") {
		name = name[len("speckit-"):]
	}
	name = strings.ReplaceAll(name, ".", separator)
	return "/speckit" + separator + name
}

// resolveDynamicCommandRefs ports _resolve_dynamic_command_refs: render script
// runtime command helpers for managed shared infra copies.
func resolveDynamicCommandRefs(content, separator string) string {
	content = bashFormatCommandRe.ReplaceAllStringFunc(content, func(m string) string {
		sub := bashFormatCommandRe.FindStringSubmatch(m)
		return formatSpeckitCommand(firstNonEmpty(sub[1], sub[2], sub[3]), separator)
	})
	return powershellFormatCommandRe.ReplaceAllStringFunc(content, func(m string) string {
		sub := powershellFormatCommandRe.FindStringSubmatch(m)
		return "'" + formatSpeckitCommand(firstNonEmpty(sub[1], sub[2]), separator) + "'"
	})
}

// -- refresh_shared_templates -------------------------------------------------

// RefreshOptions carries the keyword arguments of refresh_shared_templates.
type RefreshOptions struct {
	Version         string
	InvokeSeparator string
	Force           bool
}

// RefreshSharedTemplates refreshes default-sensitive shared templates without
// touching scripts. Ports refresh_shared_templates.
func RefreshSharedTemplates(projectPath string, opts RefreshOptions) error {
	invokeSeparator := opts.InvokeSeparator
	if invokeSeparator == "" {
		invokeSeparator = "."
	}

	if !assets.HasDir("templates") {
		return nil
	}
	cp := assets.CorePack()

	mf := LoadSpeckitManifest(projectPath, opts.Version)
	trackedFiles := mf.Files()
	modList, err := mf.CheckModified()
	if err != nil {
		return err
	}
	modified := make(map[string]bool, len(modList))
	for _, m := range modList {
		modified[m] = true
	}

	var skippedFiles []string
	type planned struct{ dst, rel, content string }
	var plannedUpdates []planned

	destTemplates := filepath.Join(projectPath, ".specify", "templates")
	if err := ensureSafeSharedDirectory(projectPath, destTemplates, true, defaultDirContext); err != nil {
		return err
	}

	entries, _ := fs.ReadDir(cp, "templates")
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == "vscode-settings.json" || strings.HasPrefix(name, ".") {
			continue
		}
		dst := filepath.Join(destTemplates, name)
		if err := ensureSafeSharedDestination(projectPath, dst, true); err != nil {
			return err
		}
		rel, _ := lexicalRel(dst, projectPath)
		relSlash := toSlash(rel)
		if existsFollow(dst) && !opts.Force {
			if _, tracked := trackedFiles[relSlash]; !tracked || modified[relSlash] {
				skippedFiles = append(skippedFiles, relSlash)
				continue
			}
		}
		data, rerr := fs.ReadFile(cp, "templates/"+name)
		if rerr != nil {
			return rerr
		}
		content := integrations.ResolveCommandRefs(string(data), invokeSeparator)
		plannedUpdates = append(plannedUpdates, planned{dst, relSlash, content})
	}

	for _, u := range plannedUpdates {
		if err := writeSharedText(projectPath, u.dst, u.content); err != nil {
			return err
		}
		if err := mf.RecordExisting(u.rel, false); err != nil {
			return err
		}
	}

	if _, err := mf.Save(); err != nil {
		return err
	}

	if len(skippedFiles) > 0 {
		console.Print(fmt.Sprintf(
			"[yellow]⚠[/yellow]  %d modified or untracked shared template file(s) were not updated:",
			len(skippedFiles)))
		for _, rel := range skippedFiles {
			console.Print("    " + rel)
		}
	}
	return nil
}

// -- install_shared_infra -----------------------------------------------------

// InstallOptions carries the keyword arguments of install_shared_infra.
type InstallOptions struct {
	Version         string
	Force           bool
	InvokeSeparator string // default "."
	RefreshManaged  bool
	RefreshHint     string // "" means no hint
}

// InstallSharedInfra installs shared scripts and templates into projectPath.
// Ports install_shared_infra.
//
// When RefreshManaged is true, files whose on-disk hash still matches the
// previously recorded manifest hash are overwritten with the bundled version;
// files whose hash diverges are preserved as user customizations with a warning.
// Force overwrites every regular file (symlinks and symlinked-parent destinations
// are always preserved with a warning). RefreshHint is shown after the
// customization warning to tell the user which flag would overwrite their
// customizations.
func InstallSharedInfra(projectPath, scriptType string, opts InstallOptions) (bool, error) {
	version := opts.Version
	force := opts.Force
	invokeSeparator := opts.InvokeSeparator
	if invokeSeparator == "" {
		invokeSeparator = "."
	}
	refreshManaged := opts.RefreshManaged
	refreshHint := opts.RefreshHint

	cp := assets.CorePack()
	mf := LoadSpeckitManifest(projectPath, version)
	priorHashes := mf.Files() // function-scope snapshot (a copy)

	isManaged := func(rel, dst string) bool {
		expected := priorHashes[rel]
		if expected == "" || !isRegularFile(dst) || isSymlink(dst) {
			return false
		}
		if mf.IsRecovered(rel) {
			return false
		}
		h, err := sha256File(dst)
		if err != nil {
			return false
		}
		return h == expected
	}

	var (
		skippedFiles       []string
		preservedUserFiles []string
		symlinkedFiles     []string
	)
	type copyPlan struct {
		dst, rel string
		content  []byte
		mode     fs.FileMode
	}
	type templatePlan struct{ dst, rel, content string }
	var plannedCopies []copyPlan
	var plannedTemplates []templatePlan
	// Track every shared path the current bundle produces so we can detect
	// manifest entries the core no longer ships (stale-script cleanup).
	seenRels := map[string]bool{}
	scriptsScanned := false
	variantDir := "powershell"
	if scriptType == "sh" {
		variantDir = "bash"
	}

	decideOverwrite := func(rel, dst string) (bool, string) {
		if !existsFollow(dst) {
			return true, ""
		}
		if force {
			return true, ""
		}
		if refreshManaged {
			if isManaged(rel, dst) {
				return true, ""
			}
			if _, ok := priorHashes[rel]; ok {
				return false, "preserved"
			}
			return false, "skip"
		}
		return false, "skip"
	}

	// safeDestOrBucket runs the safe-destination check, bucketing symlinked
	// paths under symlinkedFiles. It returns ok=false for symlinked paths (with
	// err==nil) and re-raises other unsafe-path errors so the operation aborts.
	safeDestOrBucket := func(dst, rel string, parentMustExist bool) (bool, error) {
		if err := ensureSafeSharedDestination(projectPath, dst, parentMustExist); err != nil {
			if asSymlinked(err) {
				symlinkedFiles = append(symlinkedFiles, rel)
				return false, nil
			}
			return false, err
		}
		return true, nil
	}

	// ensureOrBucketDir creates directory unless an ancestor is symlinked (then
	// buckets it). Other unsafe-path errors re-raise so the operation aborts.
	ensureOrBucketDir := func(directory string) (bool, error) {
		if err := ensureSafeSharedDirectory(projectPath, directory, true, defaultDirContext); err != nil {
			if asSymlinked(err) {
				rel, _ := lexicalRel(directory, projectPath)
				symlinkedFiles = append(symlinkedFiles, toSlash(rel))
				return false, nil
			}
			return false, err
		}
		return true, nil
	}

	// --- scripts ---
	if assets.HasDir("scripts") {
		destScripts := filepath.Join(projectPath, ".specify", "scripts")
		ok, err := ensureOrBucketDir(destScripts)
		if err != nil {
			return false, err
		}
		if ok {
			variantSrc := "scripts/" + variantDir
			if assets.HasDir(variantSrc) {
				destVariant := filepath.Join(destScripts, variantDir)
				ok2, err := ensureOrBucketDir(destVariant)
				if err != nil {
					return false, err
				}
				if ok2 {
					srcFiles := walkFiles(cp, variantSrc)
					for _, srcPath := range srcFiles {
						// Mark scanned only once a real source file is seen. An
						// empty (or symlink-skipped) variant keeps this False, so
						// stale-cleanup is skipped — otherwise it would treat every
						// tracked script as obsolete and delete it.
						scriptsScanned = true

						relWithin := strings.TrimPrefix(srcPath, variantSrc+"/")
						dstPath := filepath.Join(destVariant, filepath.FromSlash(relWithin))
						relSlash := destRel(projectPath, dstPath)
						seenRels[relSlash] = true
						okSafe, err := safeDestOrBucket(dstPath, relSlash, false)
						if err != nil {
							return false, err
						}
						if !okSafe {
							continue
						}
						write, bucket := decideOverwrite(relSlash, dstPath)
						if !write {
							if bucket == "preserved" {
								preservedUserFiles = append(preservedUserFiles, relSlash)
							} else {
								skippedFiles = append(skippedFiles, relSlash)
								// Record the existing-on-disk file so a fresh manifest
								// run against an already-populated .specify/ tree does
								// not silently drop it.
								if isRegularFile(dstPath) {
									if _, exists := priorHashes[relSlash]; !exists {
										if e := mf.RecordExisting(relSlash, true); e != nil {
											console.Print(fmt.Sprintf(
												"[yellow]⚠[/yellow]  could not record %s in manifest: %s",
												relSlash, e.Error()))
										}
									}
								}
							}
							continue
						}
						okDir, err := ensureOrBucketDir(filepath.Dir(dstPath))
						if err != nil {
							return false, err
						}
						if !okDir {
							continue
						}
						data, rerr := fs.ReadFile(cp, srcPath)
						if rerr != nil {
							return false, rerr
						}
						content := string(data)
						content = integrations.ResolveCommandRefs(content, invokeSeparator)
						content = resolveDynamicCommandRefs(content, invokeSeparator)
						plannedCopies = append(plannedCopies, copyPlan{
							dst:     dstPath,
							rel:     relSlash,
							content: []byte(content),
							mode:    scriptSourceMode,
						})
					}
				}
			}
		}
	}

	// --- templates ---
	if assets.HasDir("templates") {
		destTemplates := filepath.Join(projectPath, ".specify", "templates")
		ok, err := ensureOrBucketDir(destTemplates)
		if err != nil {
			return false, err
		}
		if ok {
			entries, _ := fs.ReadDir(cp, "templates")
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || name == "vscode-settings.json" || strings.HasPrefix(name, ".") {
					continue
				}
				dst := filepath.Join(destTemplates, name)
				relSlash := destRel(projectPath, dst)
				seenRels[relSlash] = true
				okSafe, err := safeDestOrBucket(dst, relSlash, true)
				if err != nil {
					return false, err
				}
				if !okSafe {
					continue
				}
				write, bucket := decideOverwrite(relSlash, dst)
				if !write {
					if bucket == "preserved" {
						preservedUserFiles = append(preservedUserFiles, relSlash)
					} else {
						skippedFiles = append(skippedFiles, relSlash)
						if isRegularFile(dst) {
							if _, exists := priorHashes[relSlash]; !exists {
								if e := mf.RecordExisting(relSlash, true); e != nil {
									console.Print(fmt.Sprintf(
										"[yellow]⚠[/yellow]  could not record %s in manifest: %s",
										relSlash, e.Error()))
								}
							}
						}
					}
					continue
				}
				data, rerr := fs.ReadFile(cp, "templates/"+name)
				if rerr != nil {
					return false, rerr
				}
				content := integrations.ResolveCommandRefs(string(data), invokeSeparator)
				plannedTemplates = append(plannedTemplates, templatePlan{dst, relSlash, content})
			}
		}
	}

	// --- apply planned writes ---
	for _, pc := range plannedCopies {
		okDir, err := ensureOrBucketDir(filepath.Dir(pc.dst))
		if err != nil {
			return false, err
		}
		if !okDir {
			continue
		}
		if err := writeSharedBytes(projectPath, pc.dst, pc.content, pc.mode); err != nil {
			return false, err
		}
		if err := mf.RecordExisting(pc.rel, false); err != nil {
			return false, err
		}
	}
	for _, pt := range plannedTemplates {
		if err := writeSharedText(projectPath, pt.dst, pt.content); err != nil {
			return false, err
		}
		if err := mf.RecordExisting(pt.rel, false); err != nil {
			return false, err
		}
	}

	if len(skippedFiles) > 0 {
		console.Print(fmt.Sprintf(
			"[yellow]⚠[/yellow]  %d shared infrastructure path(s) already exist and were not updated:",
			len(skippedFiles)))
		for _, path := range skippedFiles {
			console.Print("    " + path)
		}
		if refreshManaged && refreshHint != "" {
			console.Print(refreshHint)
		} else {
			console.Print(
				"To refresh shared infrastructure, run " +
					"[cyan]specify init --here --force[/cyan] or " +
					"[cyan]specify integration upgrade --force[/cyan].")
		}
	}

	if len(symlinkedFiles) > 0 {
		console.Print(fmt.Sprintf(
			"[yellow]⚠[/yellow]  Skipped %d symlinked shared "+
				"infrastructure path(s) — symlinks are never overwritten because they "+
				"may resolve outside the project root:", len(symlinkedFiles)))
		for _, path := range symlinkedFiles {
			console.Print("    " + path)
		}
		console.Print(
			"To restore the bundled version, remove or replace the symlink manually, " +
				"then re-run the command.")
	}

	if len(preservedUserFiles) > 0 {
		console.Print(fmt.Sprintf(
			"[yellow]⚠[/yellow]  Preserved %d customized shared "+
				"infrastructure file(s) (hash differs from previous install):",
			len(preservedUserFiles)))
		for _, path := range preservedUserFiles {
			console.Print("    " + path)
		}
		if refreshHint != "" {
			console.Print(refreshHint)
		}
	}

	// Remove stale managed scripts: paths a previous install recorded that the
	// current core no longer ships. Only run when the script source was actually
	// scanned, scoped to the active variant, and only for *managed* copies.
	if scriptsScanned {
		var staleRemoved []string
		scriptPrefix := ".specify/scripts/" + variantDir + "/"
		// Python iterates prior_hashes in manifest (insertion) order; Files()
		// returns an unordered copy, so we iterate sorted keys for determinism.
		// This only affects the order stale paths are listed in the warning.
		keys := make([]string, 0, len(priorHashes))
		for k := range priorHashes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rel := range keys {
			if seenRels[rel] || !strings.HasPrefix(rel, scriptPrefix) {
				continue
			}
			// Guard corrupted/hand-edited manifest keys before any filesystem
			// access. Absolute or ".." keys are skipped, never turned into a
			// hard failure. The lexical check is a fast reject; validateRelPath
			// resolves the join and confirms containment.
			if filepath.IsAbs(rel) || hasDotDot(rel) {
				continue
			}
			if _, err := validateRelPath(rel, projectPath); err != nil {
				continue
			}
			dst := filepath.Join(projectPath, filepath.FromSlash(rel))
			// Already gone from disk but still tracked: drop the orphaned entry.
			if !existsFollow(dst) && !isSymlink(dst) {
				mf.Remove(rel)
				continue
			}
			if !isManaged(rel, dst) {
				continue // user-modified / symlink / recovered → preserve
			}
			// Never unlink through a symlinked ancestor.
			okSafe, err := safeDestOrBucket(dst, rel, true)
			if err != nil {
				return false, err
			}
			if !okSafe {
				continue
			}
			if err := os.Remove(dst); err != nil {
				console.Print(fmt.Sprintf("[yellow]⚠[/yellow]  could not remove stale %s: %s", rel, err.Error()))
				continue
			}
			mf.Remove(rel)
			staleRemoved = append(staleRemoved, rel)
		}

		if len(staleRemoved) > 0 {
			console.Print(fmt.Sprintf(
				"[yellow]⚠[/yellow]  Removed %d obsolete shared "+
					"script(s) left by a previous install:", len(staleRemoved)))
			for _, path := range staleRemoved {
				console.Print("    " + path)
			}
		}
	}

	if _, err := mf.Save(); err != nil {
		return false, err
	}
	return true, nil
}

// destRel returns dst relative to projectPath in posix form (mirrors
// dst.relative_to(project_path).as_posix()).
func destRel(projectPath, dst string) string {
	rel, _ := lexicalRel(dst, projectPath)
	return toSlash(rel)
}

// walkFiles returns the regular-file paths under dir in the embedded FS, in
// lexical (fs.WalkDir) order.
func walkFiles(fsys fs.FS, dir string) []string {
	var out []string
	_ = fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// -- filesystem/path helpers (ports of manifest module-level helpers) ---------

// sha256File returns the hex SHA-256 digest of the file at path. Ports _sha256.
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// validateRelPath resolves rel against root and verifies it stays within root.
// Ports _validate_rel_path.
func validateRelPath(rel, root string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("Absolute paths are not allowed in manifests: %s", rel)
	}
	resolved := resolvePath(root + string(os.PathSeparator) + rel)
	rootResolved := resolvePath(root)
	if _, ok := lexicalRel(resolved, rootResolved); !ok {
		return "", fmt.Errorf(
			"Path %s resolves to %s which is outside the project root %s",
			rel, resolved, rootResolved)
	}
	return resolved, nil
}

// resolvePath mimics pathlib.Path.resolve(strict=False): make absolute, resolve
// symlinks for the longest existing prefix, leaving non-existent trailing
// components lexically normalized.
func resolvePath(p string) string {
	if !filepath.IsAbs(p) {
		if wd, err := os.Getwd(); err == nil {
			p = wd + string(os.PathSeparator) + p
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

// lexicalRel returns path relative to root using purely lexical rules
// (PurePath.relative_to). ok is false when path is not contained within root.
func lexicalRel(path, root string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}

func toSlash(p string) string { return filepath.ToSlash(p) }

// splitParts returns path components, dropping empty and "." segments while
// preserving ".." (mirrors pathlib Path.parts).
func splitParts(p string) []string {
	raw := strings.Split(filepath.ToSlash(p), "/")
	parts := make([]string, 0, len(raw))
	for _, x := range raw {
		if x == "" || x == "." {
			continue
		}
		parts = append(parts, x)
	}
	return parts
}

// hasDotDot reports whether p contains a ".." path component.
func hasDotDot(p string) bool {
	for _, part := range splitParts(p) {
		if part == ".." {
			return true
		}
	}
	return false
}

func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink != 0
}

func existsFollow(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func isRegularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// -- small string helpers -----------------------------------------------------

// capitalize mirrors Python str.capitalize (upper first rune, lower the rest).
func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return string(unicode.ToUpper(r[0])) + strings.ToLower(string(r[1:]))
}

// firstNonEmpty returns the first non-empty argument (used to select the single
// populated capture group from the quote-alternation regexes).
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// pyRepr renders s the way Python's repr() would for the {!r} conversions used
// in the verify_archive_sha256 error messages.
func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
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
