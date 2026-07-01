package extensions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/integrations"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
	"gopkg.in/yaml.v3"
)

// defaultSkillsDir mirrors specify_cli.DEFAULT_SKILLS_DIR.
const defaultSkillsDir = ".agents/skills"

// getSkillsDir returns the active skills directory for extension skill
// registration. Ports ExtensionManager._get_skills_dir (the instance method).
//
// It relies on the ResolveActiveSkillsDir deferred hook (top-level
// specify_cli.resolve_active_skills_dir); when the hook is not wired, skill
// registration is skipped, mirroring a None result.
func (m *ExtensionManager) getSkillsDir() (string, bool) {
	ensureUsable := func(dir string) (string, bool) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			printCLIWarning("resolve", "skills directory", dir, err, "Continuing without skill registration.")
			return "", false
		}
		if !isDir(dir) {
			printCLIWarning("resolve", "skills directory", dir,
				fmt.Errorf("%s is not a directory", dir), "Continuing without skill registration.")
			return "", false
		}
		return dir, true
	}

	if ResolveActiveSkillsDir == nil {
		return "", false
	}
	skillsDir, ok, err := ResolveActiveSkillsDir(m.projectRoot)
	if err != nil {
		printCLIWarning("resolve", "skills directory", "", err, "Continuing without skill registration.")
		return "", false
	}
	if !ok {
		return "", false
	}

	opts := initoptions.LoadInitOptions(m.projectRoot)
	selectedAI, isStr := opts["ai"].(string)
	if !isStr || selectedAI == "" {
		return ensureUsable(skillsDir)
	}

	meta := agents.Get(selectedAI)
	if meta != nil && meta.Registrar.Extension == "/SKILL.md" {
		agentSkillsDir := filepath.Join(m.projectRoot, agents.SkillsDir(selectedAI))
		return ensureUsable(agentSkillsDir)
	}
	return ensureUsable(skillsDir)
}

// registerExtensionSkills generates SKILL.md files for extension commands as
// agent skills. Ports ExtensionManager._register_extension_skills.
func (m *ExtensionManager) registerExtensionSkills(manifest *ExtensionManifest, extensionDir string, linkOutputs bool) []string {
	skillsDir, ok := m.getSkillsDir()
	if !ok {
		return nil
	}

	opts := initoptions.LoadInitOptions(m.projectRoot)
	selectedAI, isStr := opts["ai"].(string)
	if !isStr || selectedAI == "" {
		return nil
	}
	meta := agents.Get(selectedAI)
	integration := integrations.For(selectedAI)
	supportsArgHint := selectedAI == "claude"
	devNoSymlink := meta != nil && meta.DevNoSymlink

	written := []string{}
	for _, cmdInfo := range manifest.Commands() {
		cmdName, _ := cmdInfo["name"].(string)
		cmdFileRel, _ := cmdInfo["file"].(string)

		if filepath.IsAbs(cmdFileRel) {
			continue
		}
		extRoot := resolvePath(extensionDir)
		sourceFile := resolvePath(filepath.Join(extRoot, cmdFileRel))
		if !isRelativeToLexical(sourceFile, extRoot) {
			continue
		}
		if !isRegularFile(sourceFile) {
			continue
		}

		shortNameRaw := stripSpeckitPrefix(cmdName)
		skillName := "speckit-" + strings.ReplaceAll(shortNameRaw, ".", "-")

		skillSubdir := filepath.Join(skillsDir, skillName)
		skillFile := filepath.Join(skillSubdir, "SKILL.md")
		cacheRoot := filepath.Join(extensionDir, ".specify-dev", "extension-skills")
		cacheFile := filepath.Join(cacheRoot, skillName, "SKILL.md")
		useDevSymlink := linkOutputs && !devNoSymlink
		_ = ensureInside(cacheFile, cacheRoot)

		if pathExists(skillFile) || isSymlink(skillFile) {
			if !isExpectedDevSymlink(skillFile, cacheFile) {
				continue
			}
		}

		createdNow := !pathExists(skillSubdir)
		if err := os.MkdirAll(skillSubdir, 0o755); err != nil {
			continue
		}

		contentBytes, err := os.ReadFile(sourceFile)
		if err != nil {
			if createdNow {
				_ = os.Remove(skillSubdir)
			}
			continue
		}

		fmMap, body := registrar.ParseFrontmatter(string(contentBytes))
		fmOM := mapToOrderedMap(fmMap)
		fmOM = localAdjustScriptPaths(fmOM)
		body = registrar.ResolveSkillPlaceholders(selectedAI, fmOM, body, m.projectRoot)

		var description any = "Extension command: " + cmdName
		if d, ok := fmOM.Get("description"); ok && pyBool(d) {
			description = d
		}

		skillFM := registrar.BuildSkillFrontmatter(selectedAI, skillName, description, "extension:"+manifest.ID())
		registrar.ApplyArgumentHint(fmOM, skillFM, supportsArgHint)
		frontmatterText := util.DumpFrontmatter(skillFM)

		shortName := stripSpeckitPrefix(cmdName)
		titleName := pyTitle(strings.ReplaceAll(strings.ReplaceAll(shortName, ".", " "), "-", " "))

		skillContent := "---\n" + frontmatterText + "\n---\n\n# " + titleName + " Skill\n\n" + body + "\n"
		if integration != nil {
			skillContent = integration.PostProcessSkillContent(skillContent)
		}

		if useDevSymlink {
			writeDevSymlink(cacheFile, skillFile, skillContent)
		} else {
			if isSymlink(skillFile) {
				_ = os.Remove(skillFile)
			}
			_ = os.WriteFile(skillFile, []byte(skillContent), 0o644)
		}
		written = append(written, skillName)
	}

	return written
}

// writeDevSymlink writes the rendered skill to the dev cache and links the agent
// skill file to it, falling back to a plain file on failure. Ports the dev
// symlink branch of _register_extension_skills.
func writeDevSymlink(cacheFile, skillFile, content string) {
	err := func() error {
		if err := os.MkdirAll(filepath.Dir(cacheFile), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(cacheFile, []byte(content), 0o644); err != nil {
			return err
		}
		if pathExists(skillFile) || isSymlink(skillFile) {
			_ = os.Remove(skillFile)
		}
		target, rerr := filepath.Rel(filepath.Dir(skillFile), cacheFile)
		if rerr != nil {
			return rerr
		}
		return os.Symlink(target, skillFile)
	}()
	if err != nil {
		if isSymlink(skillFile) {
			_ = os.Remove(skillFile)
		}
		_ = os.WriteFile(skillFile, []byte(content), 0o644)
	}
}

// isExpectedDevSymlink reports whether an existing skill file is a symlink to its
// dev cache. Ports ExtensionManager._is_expected_dev_symlink.
func isExpectedDevSymlink(skillFile, cacheFile string) bool {
	if !isSymlink(skillFile) {
		return false
	}
	target, err := os.Readlink(skillFile)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(skillFile), target)
	}
	return resolvePath(target) == resolvePath(cacheFile)
}

// unregisterExtensionSkills removes SKILL.md directories for extension skills.
// Ports ExtensionManager._unregister_extension_skills.
func (m *ExtensionManager) unregisterExtensionSkills(skillNames []string, extensionID, skillsDir string) {
	if len(skillNames) == 0 {
		return
	}
	if skillsDir == "" {
		if d, ok := m.getSkillsDir(); ok {
			skillsDir = d
		}
	}

	removeIn := func(baseDir string) {
		for _, skillName := range skillNames {
			if !singlePathComponent(skillName) {
				continue
			}
			skillSubdir := resolvePath(filepath.Join(baseDir, skillName))
			if !isRelativeToLexical(skillSubdir, resolvePath(baseDir)) {
				continue
			}
			if !isDir(skillSubdir) {
				continue
			}
			skillMd := filepath.Join(skillSubdir, "SKILL.md")
			if !isRegularFile(skillMd) {
				continue
			}
			if skillMetadataSource(skillMd) != "extension:"+extensionID {
				continue
			}
			_ = os.RemoveAll(skillSubdir)
		}
	}

	if skillsDir != "" {
		removeIn(skillsDir)
		return
	}

	// Fallback: scan all possible agent skills directories.
	candidateDirs := map[string]bool{}
	for _, cfg := range agents.AgentConfigMap() {
		folder := cfg.Folder
		if folder != "" {
			candidateDirs[filepath.Join(m.projectRoot, strings.TrimRight(folder, "/"), "skills")] = true
		}
	}
	candidateDirs[filepath.Join(m.projectRoot, defaultSkillsDir)] = true

	for cand := range candidateDirs {
		if !isDir(cand) {
			continue
		}
		removeIn(cand)
	}
}

// skillMetadataSource reads a SKILL.md file's metadata.source frontmatter field,
// returning "" on any read/parse failure.
func skillMetadataSource(skillMd string) string {
	raw, err := os.ReadFile(skillMd)
	if err != nil {
		return ""
	}
	s := string(raw)
	if !strings.HasPrefix(s, "---") {
		return ""
	}
	parts := strings.SplitN(s, "---", 3)
	if len(parts) < 3 {
		return ""
	}
	var fm any
	if err := yaml.Unmarshal([]byte(parts[1]), &fm); err != nil {
		return ""
	}
	fmMap, ok := asStringMap(normalizeYAML(fm))
	if !ok {
		return ""
	}
	md, ok := asStringMap(fmMap["metadata"])
	if !ok {
		return ""
	}
	src, _ := md["source"].(string)
	return src
}

// mapToOrderedMap converts a plain frontmatter map to a registrar.OrderedMap
// (nested maps recursively), so it satisfies the registrar skill helpers'
// *OrderedMap signatures. Top-level key order is not preserved, but it never
// reaches the rendered output (which uses BuildSkillFrontmatter).
func mapToOrderedMap(m map[string]any) *registrar.OrderedMap {
	om := registrar.NewOrderedMap()
	for k, v := range m {
		om.Set(k, toOrderedValue(v))
	}
	return om
}

func toOrderedValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return mapToOrderedMap(t)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = toOrderedValue(t[i])
		}
		return out
	default:
		return v
	}
}

// localAdjustScriptPaths rewrites project-relative script paths in the scripts
// mapping. Ports CommandRegistrar._adjust_script_paths using exported primitives.
func localAdjustScriptPaths(fm *registrar.OrderedMap) *registrar.OrderedMap {
	if v, ok := fm.Get("scripts"); ok {
		if scripts, ok := v.(*registrar.OrderedMap); ok {
			for _, key := range scripts.Keys() {
				if sp, ok := scripts.GetOr(key, nil).(string); ok {
					scripts.Set(key, registrar.RewriteProjectRelativePaths(sp))
				}
			}
		}
	}
	return fm
}

// singlePathComponent reports whether name is a single path component (no
// separators), mirroring the len(Path(name).parts) != 1 guard.
func singlePathComponent(name string) bool {
	if name == "" || name == "." {
		return false
	}
	if strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\\') {
		return false
	}
	return true
}

// pyTitle mirrors Python str.title(): the first letter of each run of letters is
// uppercased, the rest lowercased; non-letters reset the run.
func pyTitle(s string) string {
	var b strings.Builder
	prevAlpha := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			if prevAlpha {
				b.WriteRune(unicode.ToLower(r))
			} else {
				b.WriteRune(unicode.ToUpper(r))
			}
			prevAlpha = true
		} else {
			b.WriteRune(r)
			prevAlpha = false
		}
	}
	return b.String()
}
