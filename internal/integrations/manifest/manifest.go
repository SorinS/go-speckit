// Package manifest ports src/specify_cli/integrations/manifest.py.
//
// It implements a hash-tracked installation manifest for integrations. Each
// installed integration records the files it created together with their
// SHA-256 hashes. On uninstall only files whose hash still matches the recorded
// value are removed — modified files are left in place and reported to the
// caller.
//
// The on-disk manifest lives at:
//
//	<project_root>/.specify/integrations/<key>.manifest.json
//
// and has the shape (field order is significant and matches the Python output):
//
//	{
//	  "integration": "<key>",
//	  "version": "<cli version>",
//	  "installed_at": "<ISO-8601 UTC timestamp>",
//	  "files": { "<rel/path>": "<sha256 hex>", ... },   // insertion order
//	  "recovered_files": [ "<rel/path>", ... ]          // sorted, omitted if empty
//	}
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// -- Low-level helpers (port of module-level functions) -----------------------

// sha256File returns the hex SHA-256 digest of the file at path.
// Ports _sha256.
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

// resolvePath mimics Python's pathlib.Path.resolve(strict=False): it makes the
// path absolute and resolves symlinks for the longest existing prefix, leaving
// any non-existent trailing components lexically normalized. project_root is
// pre-resolved in the constructor, so collapsing lexical ".." against an
// already-resolved root is safe.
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

// absolutePath mimics pathlib.Path.absolute(): make absolute without resolving
// symlinks or normalizing ".." segments.
func absolutePath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if wd, err := os.Getwd(); err == nil {
		return wd + string(os.PathSeparator) + p
	}
	return p
}

// lexicalRel returns the relative path of path against root using purely
// lexical rules (the equivalent of PurePath.relative_to). The boolean is false
// when path is not contained within root.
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

// splitParts returns the path components, dropping empty and "." segments while
// preserving ".." (mirrors pathlib's Path.parts after normalization of ".").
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

// validateRelPath resolves rel against root and verifies it stays within root.
// Ports _validate_rel_path. Returns the resolved absolute path.
func validateRelPath(rel, root string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("Absolute paths are not allowed in manifests: %s", rel)
	}
	// Mirror PurePath truediv (root / rel) which concatenates without cleaning,
	// then resolve like Path.resolve().
	resolved := resolvePath(root + string(os.PathSeparator) + rel)
	rootResolved := resolvePath(root)
	if _, ok := lexicalRel(resolved, rootResolved); !ok {
		return "", fmt.Errorf(
			"Path %s resolves to %s which is outside the project root %s",
			rel, resolved, rootResolved,
		)
	}
	return resolved, nil
}

// manifestPathLabel ports _manifest_path_label.
func manifestPathLabel(root, path string) string {
	if rel, ok := lexicalRel(path, root); ok {
		return toSlash(rel)
	}
	return toSlash(path)
}

// ensureSafeManifestDirectory ports _ensure_safe_manifest_directory: it creates
// a manifest directory without following symlinked parents.
func ensureSafeManifestDirectory(root, directory string) error {
	rootResolved := resolvePath(root)
	rel, ok := lexicalRel(directory, root)
	if !ok {
		label := manifestPathLabel(root, directory)
		return fmt.Errorf("Integration manifest directory escapes project root: %s", label)
	}

	current := root
	for _, part := range splitParts(rel) {
		current = filepath.Join(current, part)
		label := manifestPathLabel(root, current)
		if isSymlink(current) {
			return fmt.Errorf("Refusing to use symlinked integration manifest directory: %s", label)
		}
		if existsFollow(current) {
			if !isDir(current) {
				return fmt.Errorf("Integration manifest directory path is not a directory: %s", label)
			}
			if _, ok := lexicalRel(resolvePath(current), rootResolved); !ok {
				return fmt.Errorf("Integration manifest directory escapes project root: %s", label)
			}
			continue
		}
		if err := os.Mkdir(current, 0o777); err != nil {
			return err
		}
		if _, ok := lexicalRel(resolvePath(current), rootResolved); !ok {
			return fmt.Errorf("Integration manifest directory escapes project root: %s", label)
		}
	}
	return nil
}

// ensureSafeManifestDestination ports _ensure_safe_manifest_destination: it
// refuses manifest writes that would escape the project or follow symlinks.
func ensureSafeManifestDestination(root, path string) error {
	rootResolved := resolvePath(root)
	if err := ensureSafeManifestDirectory(root, filepath.Dir(path)); err != nil {
		return err
	}
	label := manifestPathLabel(root, path)
	if isSymlink(path) {
		return fmt.Errorf("Refusing to overwrite symlinked integration manifest path: %s", label)
	}
	if existsFollow(path) {
		if !isRegularFile(path) {
			return fmt.Errorf("Integration manifest path is not a file: %s", label)
		}
		if _, ok := lexicalRel(resolvePath(path), rootResolved); !ok {
			return fmt.Errorf("Integration manifest path escapes project root: %s", label)
		}
	}
	return nil
}

// -- orderedFiles: an insertion-ordered string->string map --------------------

// orderedFiles preserves insertion order so the serialized manifest matches the
// Python dict ordering and so check_modified / uninstall iterate deterministically.
type orderedFiles struct {
	keys []string
	m    map[string]string
}

func newOrderedFiles() *orderedFiles {
	return &orderedFiles{m: map[string]string{}}
}

func (o *orderedFiles) set(k, v string) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *orderedFiles) delete(k string) bool {
	if _, ok := o.m[k]; !ok {
		return false
	}
	delete(o.m, k)
	for i, kk := range o.keys {
		if kk == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
	return true
}

func (o *orderedFiles) copyMap() map[string]string {
	c := make(map[string]string, len(o.m))
	for k, v := range o.m {
		c[k] = v
	}
	return c
}

// -- IntegrationManifest ------------------------------------------------------

// IntegrationManifest tracks files installed by a single integration.
// Ports the IntegrationManifest class.
type IntegrationManifest struct {
	key         string
	projectRoot string
	version     string
	files       *orderedFiles       // rel_path -> sha256 hex
	recovered   map[string]struct{} // paths recorded with recovered=true
	installedAt string
}

// New constructs an IntegrationManifest. Ports IntegrationManifest.__init__.
//
// When resolveProjectRoot is true, projectRoot is resolved (symlinks followed);
// otherwise it is only made absolute.
func New(key, projectRoot, version string, resolveProjectRoot bool) *IntegrationManifest {
	var root string
	if resolveProjectRoot {
		root = resolvePath(projectRoot)
	} else {
		root = absolutePath(projectRoot)
	}
	return &IntegrationManifest{
		key:         key,
		projectRoot: root,
		version:     version,
		files:       newOrderedFiles(),
		recovered:   map[string]struct{}{},
	}
}

// Key returns the integration identifier.
func (mf *IntegrationManifest) Key() string { return mf.key }

// Version returns the recorded CLI version string.
func (mf *IntegrationManifest) Version() string { return mf.version }

// SetVersion overrides the recorded CLI version string. Ports the Python
// `manifest.version = version` assignment used by load_speckit_manifest.
func (mf *IntegrationManifest) SetVersion(version string) { mf.version = version }

// ProjectRoot returns the (resolved/absolute) project root.
func (mf *IntegrationManifest) ProjectRoot() string { return mf.projectRoot }

// InstalledAt returns the recorded install timestamp (empty until saved/loaded).
func (mf *IntegrationManifest) InstalledAt() string { return mf.installedAt }

// ManifestPath returns the path to the on-disk manifest JSON.
// Ports the manifest_path property.
func (mf *IntegrationManifest) ManifestPath() string {
	return filepath.Join(mf.projectRoot, ".specify", "integrations", mf.key+".manifest.json")
}

func (mf *IntegrationManifest) normKey(absPath string) string {
	rel, _ := lexicalRel(absPath, mf.projectRoot)
	return toSlash(rel)
}

// RecordFile writes content to relPath (relative to project root) and records
// its hash. Ports record_file. Returns the absolute path of the written file.
//
// (The Python accepts str|bytes; callers here pass the raw bytes.)
func (mf *IntegrationManifest) RecordFile(relPath string, content []byte) (string, error) {
	absPath, err := validateRelPath(relPath, mf.projectRoot)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o777); err != nil {
		return "", err
	}
	if err := os.WriteFile(absPath, content, 0o666); err != nil {
		return "", err
	}
	normalized := mf.normKey(absPath)
	sum := sha256.Sum256(content)
	mf.files.set(normalized, hex.EncodeToString(sum[:]))
	// record_file writes produced content, so any prior recovered marker for
	// this path is no longer accurate.
	delete(mf.recovered, normalized)
	return absPath, nil
}

// RecordExisting records the hash of an already-existing regular file at
// relPath. Ports record_existing. When recovered is true the path is also added
// to the recovered set.
func (mf *IntegrationManifest) RecordExisting(relPath string, recovered bool) error {
	// Cheap lexical pre-check first so absolute / parent-traversal paths don't
	// trigger a filesystem stat outside the project root.
	if filepath.IsAbs(relPath) || hasDotDot(relPath) {
		if _, err := validateRelPath(relPath, mf.projectRoot); err != nil {
			return err
		}
		// Path normalizes inside root (e.g. "dir/../file.txt"). Reject anyway:
		// manifest keys must be canonical.
		return fmt.Errorf(
			"Manifest paths must be canonical; '..' segments are not allowed (got %s)",
			relPath,
		)
	}
	// Walk each path component before resolution so a symlinked ancestor cannot
	// be silently followed down to a target outside the project root.
	walk := mf.projectRoot
	for _, part := range splitParts(relPath) {
		walk = filepath.Join(walk, part)
		if isSymlink(walk) {
			symRel, _ := lexicalRel(walk, mf.projectRoot)
			return fmt.Errorf(
				"Refusing to record symlinked manifest path: %s (symlinked at %s)",
				relPath, toSlash(symRel),
			)
		}
	}
	absPath, err := validateRelPath(relPath, mf.projectRoot)
	if err != nil {
		return err
	}
	if !isRegularFile(absPath) {
		return fmt.Errorf("Manifest path is not a regular file: %s", relPath)
	}
	normalized := mf.normKey(absPath)
	h, err := sha256File(absPath)
	if err != nil {
		return err
	}
	mf.files.set(normalized, h)
	if recovered {
		mf.recovered[normalized] = struct{}{}
	} else {
		delete(mf.recovered, normalized)
	}
	return nil
}

// Remove drops relPath from the tracked file set and any recovered marker.
// Ports remove. It does NOT touch the file on disk. Returns true if an entry
// was present and removed.
func (mf *IntegrationManifest) Remove(relPath string) bool {
	if filepath.IsAbs(relPath) || hasDotDot(relPath) {
		return false
	}
	absPath, err := validateRelPath(relPath, mf.projectRoot)
	if err != nil {
		return false
	}
	normalized := mf.normKey(absPath)
	delete(mf.recovered, normalized)
	return mf.files.delete(normalized)
}

// Files returns a copy of the {rel_path: sha256} mapping. Ports the files property.
func (mf *IntegrationManifest) Files() map[string]string {
	return mf.files.copyMap()
}

// RecoveredFiles returns a sorted copy of the set of paths recorded with
// recovered=true. Ports the recovered_files property (returned sorted for
// determinism; Python returns an unordered set copy).
func (mf *IntegrationManifest) RecoveredFiles() []string {
	return sortedSetKeys(mf.recovered)
}

// IsRecovered reports whether relPath was recorded via RecordExisting with
// recovered=true. Ports is_recovered.
func (mf *IntegrationManifest) IsRecovered(relPath string) bool {
	if filepath.IsAbs(relPath) || hasDotDot(relPath) {
		return false
	}
	absPath, err := validateRelPath(relPath, mf.projectRoot)
	if err != nil {
		return false
	}
	normalized := mf.normKey(absPath)
	_, ok := mf.recovered[normalized]
	return ok
}

// CheckModified returns relative paths of tracked files whose content changed
// on disk. Ports check_modified.
func (mf *IntegrationManifest) CheckModified() ([]string, error) {
	var modified []string
	for _, rel := range mf.files.keys {
		expected := mf.files.m[rel]
		// Skip paths that are absolute or attempt to escape the project root.
		if filepath.IsAbs(rel) || hasDotDot(rel) {
			continue
		}
		absPath := filepath.Join(mf.projectRoot, rel)
		lst, lerr := os.Lstat(absPath)
		if lerr != nil {
			// Neither exists nor a symlink.
			continue
		}
		// Treat symlinks and non-regular-files as modified.
		if lst.Mode()&os.ModeSymlink != 0 {
			modified = append(modified, rel)
			continue
		}
		if !lst.Mode().IsRegular() {
			modified = append(modified, rel)
			continue
		}
		h, err := sha256File(absPath)
		if err != nil {
			return nil, err
		}
		if h != expected {
			modified = append(modified, rel)
		}
	}
	return modified, nil
}

// Uninstall removes tracked files whose hash still matches. Ports uninstall.
//
// projectRoot overrides the recorded project root when non-empty. When force is
// true, files are removed even if modified. Returns (removed, skipped) as
// absolute paths.
func (mf *IntegrationManifest) Uninstall(projectRoot string, force bool) (removed, skipped []string, err error) {
	var root string
	if projectRoot != "" {
		root = resolvePath(projectRoot)
	} else {
		root = resolvePath(mf.projectRoot)
	}

	for _, rel := range mf.files.keys {
		expected := mf.files.m[rel]
		// Use non-resolved path for deletion so symlinks themselves are
		// removed, not their targets.
		path := root + string(os.PathSeparator) + rel
		// Validate containment lexically (without following symlinks).
		if _, ok := lexicalRel(filepath.Clean(path), root); !ok {
			continue
		}
		lst, lerr := os.Lstat(path)
		if lerr != nil {
			// Not exists and not a symlink.
			continue
		}
		isSym := lst.Mode()&os.ModeSymlink != 0
		// Skip directories — manifest only tracks files.
		if !lst.Mode().IsRegular() && !isSym {
			skipped = append(skipped, path)
			continue
		}
		// Never follow symlinks when comparing hashes. Only remove symlinks
		// when forced, to avoid acting on tampered entries.
		if isSym {
			if !force {
				skipped = append(skipped, path)
				continue
			}
		} else {
			if !force {
				h, herr := sha256File(path)
				if herr != nil {
					return nil, nil, herr
				}
				if h != expected {
					skipped = append(skipped, path)
					continue
				}
			}
		}
		if rmErr := os.Remove(path); rmErr != nil {
			skipped = append(skipped, path)
			continue
		}
		removed = append(removed, path)
		// Clean up empty parent directories up to project root.
		parent := filepath.Dir(path)
		for parent != root {
			if e := os.Remove(parent); e != nil { // only succeeds if empty
				break
			}
			parent = filepath.Dir(parent)
		}
	}

	// Remove the manifest file itself.
	manifestFile := filepath.Join(root, ".specify", "integrations", mf.key+".manifest.json")
	if existsFollow(manifestFile) {
		_ = os.Remove(manifestFile)
		parent := filepath.Dir(manifestFile)
		for parent != root {
			if e := os.Remove(parent); e != nil {
				break
			}
			parent = filepath.Dir(parent)
		}
	}

	return removed, skipped, nil
}

// -- Persistence --------------------------------------------------------------

// jsonString encodes s as a JSON string without HTML escaping (to match
// Python's json.dumps, which does not escape <, >, &).
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(b.String(), "\n")
}

func sortedSetKeys(m map[string]struct{}) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// serialize renders the manifest exactly like Python's
// json.dumps(data, indent=2) + "\n": 2-space indent, ": " key/value separator,
// fields in fixed order, files in insertion order, recovered_files sorted and
// omitted when empty.
func (mf *IntegrationManifest) serialize() []byte {
	var b strings.Builder
	b.WriteString("{\n")
	b.WriteString("  \"integration\": ")
	b.WriteString(jsonString(mf.key))
	b.WriteString(",\n")
	b.WriteString("  \"version\": ")
	b.WriteString(jsonString(mf.version))
	b.WriteString(",\n")
	b.WriteString("  \"installed_at\": ")
	b.WriteString(jsonString(mf.installedAt))
	b.WriteString(",\n")

	if len(mf.files.keys) == 0 {
		b.WriteString("  \"files\": {}")
	} else {
		b.WriteString("  \"files\": {\n")
		for i, k := range mf.files.keys {
			b.WriteString("    ")
			b.WriteString(jsonString(k))
			b.WriteString(": ")
			b.WriteString(jsonString(mf.files.m[k]))
			if i < len(mf.files.keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString("  }")
	}

	if len(mf.recovered) > 0 {
		rec := sortedSetKeys(mf.recovered)
		b.WriteString(",\n  \"recovered_files\": [\n")
		for i, p := range rec {
			b.WriteString("    ")
			b.WriteString(jsonString(p))
			if i < len(rec)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString("  ]")
	}

	b.WriteString("\n}\n")
	return []byte(b.String())
}

// nowISO returns the current UTC time formatted like Python's
// datetime.now(timezone.utc).isoformat().
func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")
}

// Save writes the manifest to disk atomically and returns the manifest path.
// Ports save.
func (mf *IntegrationManifest) Save() (string, error) {
	if mf.installedAt == "" {
		mf.installedAt = nowISO()
	}
	content := mf.serialize()
	path := mf.ManifestPath()

	if err := ensureSafeManifestDestination(mf.projectRoot, path); err != nil {
		return "", err
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	// Mirror Python's finally: remove the temp file if it still exists.
	defer func() {
		if _, e := os.Lstat(tmpName); e == nil {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return "", err
	}
	if err := ensureSafeManifestDestination(mf.projectRoot, path); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", err
	}
	return path, nil
}

// pyTypeName returns the Python type name for a json.Unmarshal-decoded value,
// used to reproduce the "got <type>" error message.
func pyTypeName(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case float64:
		if !math.IsInf(t, 0) && !math.IsNaN(t) && t == math.Trunc(t) {
			return "int"
		}
		return "float"
	case string:
		return "str"
	case []interface{}:
		return "list"
	case map[string]interface{}:
		return "dict"
	default:
		return "object"
	}
}

// parseOrderedInto decodes a JSON object of string->string into of, preserving
// key order. raw must be a JSON object whose values are all strings.
func parseOrderedInto(of *orderedFiles, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("not an object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := kt.(string)
		if !ok {
			return fmt.Errorf("non-string key")
		}
		var val interface{}
		if err := dec.Decode(&val); err != nil {
			return err
		}
		s, ok := val.(string)
		if !ok {
			return fmt.Errorf("non-string value")
		}
		of.set(key, s)
	}
	return nil
}

// Load loads an existing manifest from disk. Ports the load classmethod.
//
// Returns an error wrapping fs.ErrNotExist (via os.ReadFile) if the manifest
// does not exist, mirroring Python's FileNotFoundError.
func Load(key, projectRoot string, resolveProjectRoot bool) (*IntegrationManifest, error) {
	inst := New(key, projectRoot, "", resolveProjectRoot)
	path := inst.ManifestPath()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var top interface{}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("Integration manifest at %s contains invalid JSON", path)
	}

	m, ok := top.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf(
			"Integration manifest at %s must be a JSON object, got %s",
			path, pyTypeName(top),
		)
	}

	// files: default {} when absent; must be a mapping of string -> string.
	files := newOrderedFiles()
	if fv, present := m["files"]; present {
		fmap, isMap := fv.(map[string]interface{})
		if !isMap {
			return nil, fmt.Errorf(
				"Integration manifest 'files' at %s must be a mapping of string paths to string hashes",
				path,
			)
		}
		for _, vv := range fmap {
			if _, sok := vv.(string); !sok {
				return nil, fmt.Errorf(
					"Integration manifest 'files' at %s must be a mapping of string paths to string hashes",
					path,
				)
			}
		}
		// Re-parse for deterministic key order.
		var rawStruct struct {
			Files json.RawMessage `json:"files"`
		}
		_ = json.Unmarshal(data, &rawStruct)
		if err := parseOrderedInto(files, rawStruct.Files); err != nil {
			return nil, fmt.Errorf(
				"Integration manifest 'files' at %s must be a mapping of string paths to string hashes",
				path,
			)
		}
	}

	if v, present := m["version"]; present {
		if s, sok := v.(string); sok {
			inst.version = s
		}
	}
	if v, present := m["installed_at"]; present {
		if s, sok := v.(string); sok {
			inst.installedAt = s
		}
	}
	inst.files = files

	// recovered_files: default [] when absent; must be a list of strings.
	recovered := map[string]struct{}{}
	if rv, present := m["recovered_files"]; present {
		rlist, isList := rv.([]interface{})
		if !isList {
			return nil, fmt.Errorf(
				"Integration manifest 'recovered_files' at %s must be a list of string paths",
				path,
			)
		}
		for _, pv := range rlist {
			s, sok := pv.(string)
			if !sok {
				return nil, fmt.Errorf(
					"Integration manifest 'recovered_files' at %s must be a list of string paths",
					path,
				)
			}
			recovered[s] = struct{}{}
		}
	}
	// Drop recovered_files entries that don't correspond to tracked files.
	for k := range recovered {
		if _, ok := files.m[k]; !ok {
			delete(recovered, k)
		}
	}
	inst.recovered = recovered

	// Integration key consistency check.
	if v, present := m["integration"]; present {
		if s, sok := v.(string); sok && s != "" && s != key {
			return nil, fmt.Errorf(
				"Manifest at %s belongs to integration '%s', not '%s'",
				path, s, key,
			)
		}
	}

	return inst, nil
}
