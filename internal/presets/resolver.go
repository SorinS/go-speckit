package presets

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/assets"
	"github.com/sorins/go-speckit/internal/registrar"
	"gopkg.in/yaml.v3"
)

// ref is a resolved template location. path is an OS path unless bundled, in
// which case it is a path relative to the embedded core_pack (assets.CorePack).
type ref struct {
	path    string
	bundled bool
}

func (r *ref) exists() bool {
	if r.bundled {
		info, err := fs.Stat(assets.CorePack(), r.path)
		return err == nil && !info.IsDir()
	}
	return pathExists(r.path)
}

func (r *ref) readText() (string, error) {
	if r.bundled {
		b, err := fs.ReadFile(assets.CorePack(), r.path)
		return string(b), err
	}
	b, err := os.ReadFile(r.path)
	return string(b), err
}

func (r *ref) base() string { return filepath.Base(r.path) }

// isRelativeTo reports whether the OS path is inside base (never true for a
// bundled ref, mirroring Path.is_relative_to for an embedded path).
func (r *ref) isRelativeTo(base string) bool {
	if r.bundled {
		return false
	}
	return pathIsRelativeTo(r.path, base)
}

func bundledExists(rel string) bool {
	info, err := fs.Stat(assets.CorePack(), rel)
	return err == nil && !info.IsDir()
}

// pathIsRelativeTo mirrors pathlib.Path.is_relative_to (lexical containment).
func pathIsRelativeTo(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// layerInfo is one entry in a resolved priority stack.
type layerInfo struct {
	ref      *ref
	source   string
	strategy string
}

// extPrioEntry is one (priority, ext_id, metadata) from
// _get_all_extensions_by_priority.
type extPrioEntry struct {
	priority int
	extID    string
	meta     *orderedObject // nil for an unregistered directory
}

// PresetResolver resolves template names to file paths using a priority stack:
//  1. .specify/templates/overrides/          — project-local overrides
//  2. .specify/presets/<preset-id>/          — installed presets
//  3. .specify/extensions/<ext-id>/          — extension-provided templates
//  4. .specify/templates/                    — core templates
//  5. bundled core_pack                      — shipped defaults (embedded)
type PresetResolver struct {
	projectRoot   string
	templatesDir  string
	presetsDir    string
	overridesDir  string
	extensionsDir string

	manifestCache     map[string]*PresetManifest
	manifestCacheDone map[string]bool
}

// NewPresetResolver initializes a resolver rooted at projectRoot.
func NewPresetResolver(projectRoot string) *PresetResolver {
	templatesDir := filepath.Join(projectRoot, ".specify", "templates")
	return &PresetResolver{
		projectRoot:       projectRoot,
		templatesDir:      templatesDir,
		presetsDir:        filepath.Join(projectRoot, ".specify", "presets"),
		overridesDir:      filepath.Join(templatesDir, "overrides"),
		extensionsDir:     filepath.Join(projectRoot, ".specify", "extensions"),
		manifestCache:     map[string]*PresetManifest{},
		manifestCacheDone: map[string]bool{},
	}
}

// getManifest returns a cached preset manifest, parsing on first access (nil
// cached for missing/invalid manifests).
func (r *PresetResolver) getManifest(packDir string) *PresetManifest {
	key := packDir
	if r.manifestCacheDone[key] {
		return r.manifestCache[key]
	}
	manifestPath := filepath.Join(packDir, "preset.yml")
	var m *PresetManifest
	if pathExists(manifestPath) {
		if parsed, err := NewPresetManifest(manifestPath); err == nil {
			m = parsed
		}
	}
	r.manifestCache[key] = m
	r.manifestCacheDone[key] = true
	return m
}

// getAllExtensionsByPriority ports
// PresetResolver._get_all_extensions_by_priority.
func (r *PresetResolver) getAllExtensionsByPriority() []extPrioEntry {
	if !pathExists(r.extensionsDir) {
		return nil
	}
	registry := newExtRegistry(r.extensionsDir)
	registeredIDs := registry.keys()
	allRegistered := registry.listByPriority(true)

	var all []extPrioEntry
	for _, e := range allRegistered {
		if !pyBool(e.Meta.GetOr("enabled", true)) {
			continue
		}
		priority := normalizePriorityDefault(e.Meta.GetOr("priority", nil))
		all = append(all, extPrioEntry{priority: priority, extID: e.ID, meta: e.Meta})
	}

	if entries, err := os.ReadDir(r.extensionsDir); err == nil {
		for _, d := range entries {
			if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				continue
			}
			if !registeredIDs[d.Name()] {
				all = append(all, extPrioEntry{priority: 10, extID: d.Name(), meta: nil})
			}
		}
	}

	sort.SliceStable(all, func(i, j int) bool {
		if all[i].priority != all[j].priority {
			return all[i].priority < all[j].priority
		}
		return all[i].extID < all[j].extID
	})
	return all
}

// coreStem extracts the "speckit.<stem>" stem, or ("", false).
func coreStem(templateName string) (string, bool) {
	if strings.HasPrefix(templateName, "speckit.") {
		return templateName[len("speckit."):], true
	}
	return "", false
}

func subdirsFor(templateType string) []string {
	switch templateType {
	case "template":
		return []string{"templates", ""}
	case "command":
		return []string{"commands"}
	case "script":
		return []string{"scripts"}
	default:
		return []string{""}
	}
}

func extFor(templateType string) string {
	if templateType == "script" {
		return ".sh"
	}
	return ".md"
}

func joinSub(base, subdir, name, ext string) string {
	if subdir != "" {
		return filepath.Join(base, subdir, name+ext)
	}
	return filepath.Join(base, name+ext)
}

// resolve ports PresetResolver.resolve.
func (r *PresetResolver) resolve(templateName, templateType string, skipPresets bool) *ref {
	subdirs := subdirsFor(templateType)
	ext := extFor(templateType)

	// Priority 1: overrides.
	var override string
	if templateType == "script" {
		override = filepath.Join(r.overridesDir, "scripts", templateName+ext)
	} else {
		override = filepath.Join(r.overridesDir, templateName+ext)
	}
	if pathExists(override) {
		return &ref{path: override}
	}

	// Priority 2: installed presets.
	if !skipPresets && pathExists(r.presetsDir) {
		registry := NewPresetRegistry(r.presetsDir)
		for _, e := range registry.listByPriority(false) {
			packDir := filepath.Join(r.presetsDir, e.ID)
			for _, subdir := range subdirs {
				candidate := joinSub(packDir, subdir, templateName, ext)
				if pathExists(candidate) {
					return &ref{path: candidate}
				}
			}
		}
	}

	// Priority 3: extensions.
	for _, e := range r.getAllExtensionsByPriority() {
		extDir := filepath.Join(r.extensionsDir, e.extID)
		if !isDir(extDir) {
			continue
		}
		for _, subdir := range subdirs {
			candidate := joinSub(extDir, subdir, templateName, ext)
			if pathExists(candidate) {
				return &ref{path: candidate}
			}
		}
	}

	// Priority 4: core templates.
	switch templateType {
	case "template":
		core := filepath.Join(r.templatesDir, templateName+".md")
		if pathExists(core) {
			return &ref{path: core}
		}
	case "command":
		core := filepath.Join(r.templatesDir, "commands", templateName+".md")
		if pathExists(core) {
			return &ref{path: core}
		}
		if stem, ok := coreStem(templateName); ok {
			core = filepath.Join(r.templatesDir, "commands", stem+".md")
			if pathExists(core) {
				return &ref{path: core}
			}
		}
	case "script":
		core := filepath.Join(r.templatesDir, "scripts", templateName+ext)
		if pathExists(core) {
			return &ref{path: core}
		}
	}

	// Priority 5: bundled core_pack (embedded — the Go equivalent of the wheel
	// core_pack; the Python source-checkout branch does not apply).
	var candidate string
	switch templateType {
	case "template":
		candidate = "templates/" + templateName + ".md"
	case "command":
		candidate = "commands/" + templateName + ".md"
		if !bundledExists(candidate) {
			if stem, ok := coreStem(templateName); ok {
				candidate = "commands/" + stem + ".md"
			}
		}
	case "script":
		candidate = "scripts/" + templateName + ext
	default:
		candidate = templateName + ".md"
	}
	if bundledExists(candidate) {
		return &ref{path: candidate, bundled: true}
	}

	return nil
}

// resolveCore resolves while skipping installed presets (tier 2).
func (r *PresetResolver) resolveCore(templateName, templateType string) *ref {
	return r.resolve(templateName, templateType, true)
}

// resolveExtensionCommandViaManifest ports
// PresetResolver.resolve_extension_command_via_manifest.
func (r *PresetResolver) resolveExtensionCommandViaManifest(cmdName string) *ref {
	if !pathExists(r.extensionsDir) {
		return nil
	}
	for _, e := range r.getAllExtensionsByPriority() {
		extDir := filepath.Join(r.extensionsDir, e.extID)
		manifestPath := filepath.Join(extDir, "extension.yml")
		if !isFile(manifestPath) {
			continue
		}
		manifest, err := loadExtManifest(manifestPath)
		if err != nil {
			continue
		}
		for _, cmdInfo := range manifest.commands() {
			if asString(cmdInfo["name"]) != cmdName {
				continue
			}
			fileRel := asString(cmdInfo["file"])
			if fileRel == "" {
				continue
			}
			if filepath.IsAbs(fileRel) {
				continue
			}
			extRoot, err := filepath.Abs(extDir)
			if err != nil {
				continue
			}
			candidate := filepath.Join(extRoot, fileRel)
			if !pathIsRelativeTo(candidate, extRoot) {
				continue
			}
			if isFile(candidate) {
				return &ref{path: candidate}
			}
		}
	}
	return nil
}

// findInSubdirs returns the first existing candidate across subdirs.
func findInSubdirs(baseDir string, subdirs []string, templateName, ext string) *ref {
	for _, subdir := range subdirs {
		candidate := joinSub(baseDir, subdir, templateName, ext)
		if pathExists(candidate) {
			return &ref{path: candidate}
		}
	}
	return nil
}

// collectAllLayers ports PresetResolver.collect_all_layers. Layers are ordered
// highest-priority first.
func (r *PresetResolver) collectAllLayers(templateName, templateType string) []layerInfo {
	subdirs := subdirsFor(templateType)
	ext := extFor(templateType)

	var layers []layerInfo

	// Priority 1: overrides (always replace).
	var override string
	if templateType == "script" {
		override = filepath.Join(r.overridesDir, "scripts", templateName+ext)
	} else {
		override = filepath.Join(r.overridesDir, templateName+ext)
	}
	if pathExists(override) {
		layers = append(layers, layerInfo{ref: &ref{path: override}, source: "project override", strategy: "replace"})
	}

	// Priority 2: installed presets.
	if pathExists(r.presetsDir) {
		registry := NewPresetRegistry(r.presetsDir)
		for _, e := range registry.listByPriority(false) {
			packDir := filepath.Join(r.presetsDir, e.ID)
			strategy := "replace"
			manifestFilePath := ""
			manifestHasStrategy := false
			manifestFoundEntry := false
			if manifest := r.getManifest(packDir); manifest != nil {
				for _, tmpl := range manifest.Templates() {
					if asString(tmpl["name"]) == templateName && asString(tmpl["type"]) == templateType {
						strategy = tmplStrategy(tmpl)
						_, manifestHasStrategy = tmpl["strategy"]
						manifestFilePath = asString(tmpl["file"])
						manifestFoundEntry = true
						break
					}
				}
			}
			var candidate *ref
			if manifestFilePath != "" {
				manifestCandidate := filepath.Join(packDir, manifestFilePath)
				if pathExists(manifestCandidate) {
					candidate = &ref{path: manifestCandidate}
				}
			} else if !manifestFoundEntry {
				candidate = findInSubdirs(packDir, subdirs, templateName, ext)
			}
			if candidate == nil {
				continue
			}
			// Legacy fallback: no explicit manifest strategy → check the command
			// file's frontmatter for a valid strategy.
			if !manifestHasStrategy && strategy == "replace" && templateType == "command" {
				if s, ok := legacyFrontmatterStrategy(candidate); ok {
					strategy = s
				}
			}
			version := "?"
			if v := asString(e.Meta.GetOr("version", nil)); v != "" {
				version = v
			}
			layers = append(layers, layerInfo{
				ref:      candidate,
				source:   e.ID + " v" + version,
				strategy: strategy,
			})
		}
	}

	// Priority 3: extensions (always replace).
	for _, e := range r.getAllExtensionsByPriority() {
		extDir := filepath.Join(r.extensionsDir, e.extID)
		if !isDir(extDir) {
			continue
		}
		candidate := findInSubdirs(extDir, subdirs, templateName, ext)
		if candidate == nil && templateType == "command" {
			extManifestPath := filepath.Join(extDir, "extension.yml")
			if pathExists(extManifestPath) {
				if manifest, err := loadExtManifest(extManifestPath); err == nil {
					for _, cmd := range manifest.commands() {
						if asString(cmd["name"]) == templateName {
							if cmdFile := asString(cmd["file"]); cmdFile != "" {
								cpath := filepath.Join(extDir, cmdFile)
								if pathExists(cpath) {
									candidate = &ref{path: cpath}
								}
							}
							break
						}
					}
				}
			}
		}
		if candidate != nil {
			var source string
			if e.meta != nil {
				version := "?"
				if v := asString(e.meta.GetOr("version", nil)); v != "" {
					version = v
				}
				source = "extension:" + e.extID + " v" + version
			} else {
				source = "extension:" + e.extID + " (unregistered)"
			}
			layers = append(layers, layerInfo{ref: candidate, source: source, strategy: "replace"})
		}
	}

	// Priority 4: core templates (always replace).
	var core *ref
	switch templateType {
	case "template":
		c := filepath.Join(r.templatesDir, templateName+".md")
		if pathExists(c) {
			core = &ref{path: c}
		}
	case "command":
		c := filepath.Join(r.templatesDir, "commands", templateName+".md")
		if pathExists(c) {
			core = &ref{path: c}
		} else if stem, ok := coreStem(templateName); ok {
			c = filepath.Join(r.templatesDir, "commands", stem+".md")
			if pathExists(c) {
				core = &ref{path: c}
			}
		}
	case "script":
		c := filepath.Join(r.templatesDir, "scripts", templateName+ext)
		if pathExists(c) {
			core = &ref{path: c}
		}
	}
	if core != nil {
		layers = append(layers, layerInfo{ref: core, source: "core", strategy: "replace"})
	} else if bundled := r.findBundledCore(templateName, templateType, ext); bundled != nil {
		layers = append(layers, layerInfo{ref: bundled, source: "core (bundled)", strategy: "replace"})
	}

	return layers
}

// findBundledCore ports PresetResolver._find_bundled_core (embedded core_pack).
func (r *PresetResolver) findBundledCore(templateName, templateType, ext string) *ref {
	names := []string{templateName}
	if stem, ok := coreStem(templateName); ok && stem != templateName {
		names = append(names, stem)
	}
	for _, name := range names {
		var c string
		switch templateType {
		case "template":
			c = "templates/" + name + ".md"
		case "command":
			c = "commands/" + name + ".md"
		case "script":
			c = "scripts/" + name + ext
		default:
			c = name + ".md"
		}
		if bundledExists(c) {
			return &ref{path: c, bundled: true}
		}
	}
	return nil
}

// tmplStrategy reads a template entry's strategy (default "replace").
func tmplStrategy(tmpl map[string]any) string {
	if s, ok := tmpl["strategy"].(string); ok {
		return s
	}
	return "replace"
}

// legacyFrontmatterStrategy parses a command file's leading frontmatter for a
// valid strategy value (best-effort). Ports the legacy fallback in
// collect_all_layers priority 2.
func legacyFrontmatterStrategy(candidate *ref) (string, bool) {
	content, err := candidate.readText()
	if err != nil {
		return "", false
	}
	lines := splitKeepEnds(content)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return "", false
	}
	fenceEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r\n") == "---" {
			fenceEnd = i
			break
		}
	}
	if fenceEnd <= 0 {
		return "", false
	}
	fmText := strings.Join(lines[1:fenceEnd], "")
	var data any
	if err := yaml.Unmarshal([]byte(fmText), &data); err != nil {
		return "", false
	}
	m, ok := normalizeYAML(data).(map[string]any)
	if !ok {
		return "", false
	}
	if s, ok := m["strategy"].(string); ok {
		if ls := strings.ToLower(s); validPresetStrategies[ls] {
			return ls, true
		}
	}
	return "", false
}

// splitKeepEnds mirrors str.splitlines(keepends=True).
func splitKeepEnds(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		} else if s[i] == '\r' {
			if i+1 < len(s) && s[i+1] == '\n' {
				out = append(out, s[start:i+2])
				i++
			} else {
				out = append(out, s[start:i+1])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// isDir / isFile OS predicates.
func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// ---------------------------------------------------------------------------
// {CORE_TEMPLATE} substitution + hook wiring
// ---------------------------------------------------------------------------

func init() {
	registrar.SubstituteCoreTemplate = substituteCoreTemplateHook
}

// substituteCoreTemplateHook ports presets._substitute_core_template. It is
// wired into the registrar's deferred hook so strategy: "wrap" command
// registration can inline the installed core command body.
func substituteCoreTemplateHook(body, cmdName, projectRoot string, _ *registrar.CommandRegistrar) (string, *registrar.OrderedMap, error) {
	if !strings.Contains(body, "{CORE_TEMPLATE}") {
		return body, registrar.NewOrderedMap(), nil
	}
	shortName := cmdName
	if strings.HasPrefix(shortName, "speckit.") {
		shortName = shortName[len("speckit."):]
	}
	resolver := NewPresetResolver(projectRoot)
	coreFile := resolver.resolveCore(cmdName, "command")
	if coreFile == nil {
		coreFile = resolver.resolveExtensionCommandViaManifest(cmdName)
	}
	if coreFile == nil {
		coreFile = resolver.resolveCore(shortName, "command")
	}
	if coreFile == nil {
		return body, registrar.NewOrderedMap(), nil
	}
	content, err := coreFile.readText()
	if err != nil {
		return body, registrar.NewOrderedMap(), nil
	}
	coreFrontmatter, coreBody := parseFrontmatterOM(content)
	return strings.ReplaceAll(body, "{CORE_TEMPLATE}", coreBody), coreFrontmatter, nil
}
