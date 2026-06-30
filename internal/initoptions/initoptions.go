// Package initoptions ports src/specify_cli/_init_options.py:
// helpers for persisting and interpreting init options written during
// "specify init".
package initoptions

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
)

// INIT_OPTIONS_FILE is the path (relative to the project root) where the CLI
// options used during "specify init" are persisted.
//
// Ports the module-level INIT_OPTIONS_FILE constant in _init_options.py.
const INIT_OPTIONS_FILE = ".specify/init-options.json"

// SaveInitOptions persists the CLI options used during "specify init".
//
// Ports save_init_options: writes json.dumps(options, indent=2,
// sort_keys=True, ensure_ascii=False) to project_path/INIT_OPTIONS_FILE,
// creating the parent directory as needed.
func SaveInitOptions(projectPath string, options map[string]any) error {
	dest := filepath.Join(projectPath, INIT_OPTIONS_FILE)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// ensure_ascii=False => do not HTML-escape characters.
	enc.SetEscapeHTML(false)
	// indent=2; sort_keys=True is implicit for map[string]any in Go.
	enc.SetIndent("", "  ")
	if err := enc.Encode(options); err != nil {
		return err
	}
	// json.Encoder.Encode appends a trailing newline that json.dumps does
	// not; strip it to match the Python output exactly.
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))

	return os.WriteFile(dest, data, 0o644)
}

// LoadInitOptions loads persisted init options, returning an empty map when
// unavailable.
//
// Ports load_init_options: returns {} when the file is missing, unreadable, or
// not valid JSON, and only returns the payload when it is a JSON object.
func LoadInitOptions(projectPath string) map[string]any {
	path := filepath.Join(projectPath, INIT_OPTIONS_FILE)

	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}

	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		return map[string]any{}
	}

	if obj, ok := payload.(map[string]any); ok {
		return obj
	}
	return map[string]any{}
}

// IsAISkillsEnabled returns true only when init options explicitly enable AI
// skills.
//
// Ports is_ai_skills_enabled: true only when opts["ai_skills"] is exactly the
// boolean true.
func IsAISkillsEnabled(opts map[string]any) bool {
	if opts == nil {
		return false
	}
	val, ok := opts["ai_skills"]
	if !ok {
		return false
	}
	b, ok := val.(bool)
	return ok && b
}
