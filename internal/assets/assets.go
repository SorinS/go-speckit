// Package assets embeds the bundled core_pack (templates, command pages,
// scripts, extensions, presets, workflows) and provides path/version
// resolution. It ports src/specify_cli/_assets.py.
//
// In the Python build, hatchling force-includes templates/, scripts/, etc.
// into specify_cli/core_pack/ at wheel-build time. Here we embed the same
// tree so the Go binary is self-contained (air-gapped friendly).
package assets

import (
	"embed"
	"io/fs"
	"regexp"
)

//go:embed all:core_pack
var corePackFS embed.FS

// CorePack returns the embedded core_pack as an fs.FS rooted at "core_pack".
func CorePack() fs.FS {
	sub, err := fs.Sub(corePackFS, "core_pack")
	if err != nil {
		// Unreachable: the embed directive guarantees core_pack exists.
		panic(err)
	}
	return sub
}

var (
	reExtensionID = regexp.MustCompile(`^[a-z0-9-]+$`)
	reWorkflowID  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	rePresetID    = regexp.MustCompile(`^[a-z0-9-]+$`)
)

// fileExists reports whether name (relative to core_pack) is a regular file.
func fileExists(name string) bool {
	f, err := corePackFS.Open("core_pack/" + name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && !info.IsDir()
}

// dirExists reports whether name (relative to core_pack) is a directory.
func dirExists(name string) bool {
	info, err := fs.Stat(corePackFS, "core_pack/"+name)
	return err == nil && info.IsDir()
}

// LocateBundledExtension returns the embedded path ("extensions/<id>") for a
// bundled extension that has an extension.yml, or "" if not found.
// Mirrors _assets._locate_bundled_extension.
func LocateBundledExtension(extensionID string) string {
	if !reExtensionID.MatchString(extensionID) {
		return ""
	}
	p := "extensions/" + extensionID
	if fileExists(p + "/extension.yml") {
		return p
	}
	return ""
}

// LocateBundledWorkflow mirrors _assets._locate_bundled_workflow.
func LocateBundledWorkflow(workflowID string) string {
	if !reWorkflowID.MatchString(workflowID) {
		return ""
	}
	p := "workflows/" + workflowID
	if fileExists(p + "/workflow.yml") {
		return p
	}
	return ""
}

// LocateBundledPreset mirrors _assets._locate_bundled_preset.
func LocateBundledPreset(presetID string) string {
	if !rePresetID.MatchString(presetID) {
		return ""
	}
	p := "presets/" + presetID
	if fileExists(p + "/preset.yml") {
		return p
	}
	return ""
}

// HasDir reports whether a directory exists in the embedded core_pack.
func HasDir(name string) bool { return dirExists(name) }
