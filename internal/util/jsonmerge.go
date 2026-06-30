// ports src/specify_cli/_utils.py (handle_vscode_settings and merge_json_files).
package util

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/titanous/json5"
)

// HandleVSCodeSettings merges or copies a .vscode/settings.json file. Ports
// handle_vscode_settings.
//
// When the destination exists, the template (read as JSONC/JSON5) is politely
// merged in and written atomically (indent=4, trailing newline, mode bits
// preserved); when it does not exist the template file is copied. Any failure
// logs a warning and falls back to copying when no destination exists. The
// log only emits when verbose is set and no tracker is active. Note: when a
// merge rewrites the file, existing JSONC comments/trailing commas are not
// preserved.
func HandleVSCodeSettings(subItem, destFile, relPath string, verbose bool, tracker *console.StepTracker) {
	log := func(message, color string) {
		if verbose && tracker == nil {
			console.Print("[" + color + "]" + message + "[/" + color + "] " + relPath)
		}
	}

	if err := mergeOrCopyVSCodeSettings(subItem, destFile, verbose, tracker, log); err != nil {
		log("Warning: Could not merge settings: "+err.Error(), "yellow")
		if !fileExists(destFile) {
			_ = copyFile2(subItem, destFile)
		}
	}
}

func mergeOrCopyVSCodeSettings(subItem, destFile string, verbose bool, tracker *console.StepTracker, log func(string, string)) error {
	data, err := os.ReadFile(subItem)
	if err != nil {
		return err
	}
	// json5 natively supports comments and trailing commas (JSONC).
	var newSettings any
	if err := json5.Unmarshal(data, &newSettings); err != nil {
		return err
	}

	if fileExists(destFile) {
		merged, changed := MergeJSONFiles(destFile, newSettings, verbose && tracker == nil)
		if changed {
			if err := atomicWriteJSON(destFile, merged); err != nil {
				return err
			}
			log("Merged:", "green")
			log("Note: comments/trailing commas are normalized when rewritten", "yellow")
		} else {
			log("Skipped merge (preserved existing settings)", "yellow")
		}
		return nil
	}

	if err := copyFile2(subItem, destFile); err != nil {
		return err
	}
	log("Copied (no existing settings.json):", "blue")
	return nil
}

// atomicWriteJSON writes payload as indented JSON (4 spaces + trailing newline)
// to a temp file in the destination directory and atomically renames it into
// place, preserving the existing file's mode bits when possible.
func atomicWriteJSON(targetFile string, payload any) (err error) {
	dir := filepath.Dir(targetFile)
	tmp, err := os.CreateTemp(dir, filepath.Base(targetFile)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "    ")
	enc.SetEscapeHTML(false)
	if err = enc.Encode(payload); err != nil { // Encode appends a trailing '\n'.
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}

	// Best-effort mode preservation; data safety is prioritized.
	if info, statErr := os.Stat(targetFile); statErr == nil {
		_ = os.Chmod(tmpName, info.Mode().Perm())
	}

	err = os.Rename(tmpName, targetFile)
	return err
}

// MergeJSONFiles merges newContent into the JSON file at existingPath. Ports
// merge_json_files.
//
// Returns (merged, true) when the file should be (over)written with merged
// content, and (nil, false) when the existing file should be left untouched
// (the Python None semantics) — i.e. when nothing changed, the template is not
// an object, the existing content is unreadable/unparseable, or the existing
// content is not an object. When the file does not exist, the template itself
// is returned. Existing content is read as JSONC/JSON5.
func MergeJSONFiles(existingPath string, newContent any, verbose bool) (map[string]any, bool) {
	name := filepath.Base(existingPath)

	var existingContent any
	exists := fileExists(existingPath)
	if exists {
		data, err := os.ReadFile(existingPath)
		if err != nil {
			if os.IsNotExist(err) {
				// Race: file removed after the existence check.
				exists = false
			} else {
				if verbose {
					console.Print("[yellow]Warning: Could not read or parse existing JSON in " + name + " (" + err.Error() + ").[/yellow]")
				}
				return nil, false
			}
		} else if err := json5.Unmarshal(data, &existingContent); err != nil {
			if verbose {
				console.Print("[yellow]Warning: Could not read or parse existing JSON in " + name + " (" + err.Error() + ").[/yellow]")
			}
			return nil, false
		}
	}

	newMap, ok := newContent.(map[string]any)
	if !ok {
		if verbose {
			console.Print("[yellow]Warning: Template content for " + name + " is not a dictionary. Preserving existing settings.[/yellow]")
		}
		return nil, false
	}

	if !exists {
		return newMap, true
	}

	existingMap, ok := existingContent.(map[string]any)
	if !ok {
		if verbose {
			console.Print("[yellow]Warning: Existing JSON in " + name + " is not an object. Skipping merge to avoid data loss.[/yellow]")
		}
		return nil, false
	}

	merged := deepMergePolite(existingMap, newMap)

	// If nothing actually changed, signal the caller to skip rewriting so the
	// user's comments/formatting are preserved.
	if reflect.DeepEqual(merged, existingMap) {
		return nil, false
	}

	if verbose {
		console.Print("[cyan]Merged JSON file:[/cyan] " + name)
	}
	return merged, true
}

// deepMergePolite recursively merges update into base, preserving base values:
// new keys are added, existing keys are kept, and nested objects are merged only
// when both sides are objects.
func deepMergePolite(base, update map[string]any) map[string]any {
	result := make(map[string]any, len(base))
	for k, v := range base {
		result[k] = v
	}
	for k, v := range update {
		existing, present := result[k]
		if !present {
			result[k] = v
			continue
		}
		em, eIsMap := existing.(map[string]any)
		vm, vIsMap := v.(map[string]any)
		if eIsMap && vIsMap {
			result[k] = deepMergePolite(em, vm)
		}
		// Otherwise the existing value is preserved.
	}
	return result
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// copyFile2 copies src to dst, preserving the source mode bits and modification
// time (shutil.copy2 equivalent).
func copyFile2(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chmod(dst, info.Mode().Perm())
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}
