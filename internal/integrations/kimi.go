// This file ports src/specify_cli/integrations/kimi/__init__.py — the Kimi Code
// (Moonshot AI) integration, a skills-based agent using the
// .kimi-code/skills/speckit-<name>/SKILL.md layout with /skill:speckit-<name>
// invocation syntax, plus legacy migration from the old .kimi/ layout.
package integrations

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

func init() {
	RegisterOverride("kimi", func(m *agents.IntegrationMeta) Integration {
		return &KimiIntegration{SkillsIntegration{Base{Info: m}}}
	})
}

// KimiIntegration ports KimiIntegration — the Kimi Code CLI integration.
type KimiIntegration struct {
	SkillsIntegration
}

// BuildCommandInvocation ports KimiIntegration.build_command_invocation:
// Kimi's native "/skill:speckit-<stem>" slash command.
func (ki *KimiIntegration) BuildCommandInvocation(name, args string) string {
	stem := strings.TrimPrefix(name, "speckit.")
	invocation := "/skill:speckit-" + strings.ReplaceAll(stem, ".", "-")
	if args != "" {
		invocation = invocation + " " + args
	}
	return invocation
}

// PostProcessSkillContent ports KimiIntegration.post_process_skill_content:
// run the base injection, then rewrite in-skill cross-command references to
// use Kimi's "/skill:" syntax.
func (ki *KimiIntegration) PostProcessSkillContent(content string) string {
	content = ki.SkillsIntegration.PostProcessSkillContent(content)
	return strings.ReplaceAll(content, "/speckit-", "/skill:speckit-")
}

// Setup ports KimiIntegration.setup: install skills with optional legacy
// migration, refusing any symlinked destination component up front.
func (ki *KimiIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	newSkillsDir, err := ki.skillsDest(root)
	if err != nil {
		return nil, err
	}
	if kimiHasSymlinkedComponent(newSkillsDir, root) {
		return nil, fmt.Errorf(
			"Skills destination %s contains a symlinked path component; "+
				"refusing to install into it.", newSkillsDir)
	}

	// Run base setup first so new-path targets (speckit-*) exist, then
	// migrate/clean legacy dirs without risking user content loss.
	created, err := ki.SkillsIntegration.Setup(self, root, m, opts)
	if err != nil {
		return nil, err
	}

	if kimiTruthy(opts.Parsed["migrate_legacy"]) {
		oldSkillsDir := filepath.Join(root, ".kimi", "skills")
		if kimiIsSafeLegacyDir(oldSkillsDir, root) && kimiIsSafeLegacyDir(newSkillsDir, root) {
			kimiMigrateLegacyKimiSkillsDir(oldSkillsDir, newSkillsDir)
		}
	}

	return created, nil
}

// Teardown ports KimiIntegration.teardown: uninstall Kimi skills and remove
// leftover legacy directories.
func (ki *KimiIntegration) Teardown(root string, m *manifest.IntegrationManifest, force bool) (removed, skipped []string, err error) {
	removed, skipped, err = ki.SkillsIntegration.Teardown(root, m, force)
	if err != nil {
		return removed, skipped, err
	}

	oldSkillsDir := filepath.Join(root, ".kimi", "skills")
	if kimiIsSafeLegacyDir(oldSkillsDir, root) {
		hyphen, _ := filepath.Glob(filepath.Join(oldSkillsDir, "speckit-*"))
		dotted, _ := filepath.Glob(filepath.Join(oldSkillsDir, "speckit.*"))
		legacyDirs := append(append([]string{}, hyphen...), dotted...)
		sort.Strings(legacyDirs)

		for _, legacyDir := range legacyDirs {
			if kimiIsSymlink(legacyDir) || !kimiIsDir(legacyDir) {
				continue
			}
			if kimiIsSpeckitGeneratedSkill(legacyDir) {
				if e := os.RemoveAll(legacyDir); e == nil {
					removed = append(removed, legacyDir)
				} else {
					skipped = append(skipped, legacyDir)
				}
			}
		}

		_ = os.Remove(oldSkillsDir) // rmdir; ignore error if non-empty
	}

	return removed, skipped, nil
}

// kimiTruthy mirrors Python's truthiness test on parsed_options.get(...).
func kimiTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	default:
		return true
	}
}

// kimiIsSymlink reports whether path itself is a symlink (Path.is_symlink()).
func kimiIsSymlink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// kimiIsDir reports whether path is a directory, following symlinks
// (Path.is_dir()).
func kimiIsDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// kimiIsFile reports whether path is a regular file, following symlinks
// (Path.is_file()).
func kimiIsFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// kimiHasSymlinkedComponent ports _has_symlinked_component: return true when
// path escapes project_root or any component strictly between project_root and
// path (including the final one) is a symlink.
func kimiHasSymlinkedComponent(path, projectRoot string) bool {
	rel, err := filepath.Rel(projectRoot, path)
	if err != nil {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	if rel == "." {
		return false
	}
	current := projectRoot
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		if kimiIsSymlink(current) {
			return true
		}
	}
	return false
}

// kimiIsSafeLegacyDir ports _is_safe_legacy_dir: true when path is a real
// directory safely inside project_root with no symlinked component.
func kimiIsSafeLegacyDir(path, projectRoot string) bool {
	if !kimiIsDir(path) {
		return false
	}
	if kimiHasSymlinkedComponent(path, projectRoot) {
		return false
	}
	resolved := resolveAbs(path)
	root := resolveAbs(projectRoot)
	if resolved == root {
		return true
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// kimiMigrateLegacyKimiSkillsDir ports _migrate_legacy_kimi_skills_dir: migrate
// skills from the legacy ".kimi/skills/" directory to ".kimi-code/skills/".
// Returns (migrated_count, removed_count).
func kimiMigrateLegacyKimiSkillsDir(oldSkillsDir, newSkillsDir string) (int, int) {
	if !kimiIsDir(oldSkillsDir) {
		return 0, 0
	}

	migratedCount := 0
	removedCount := 0

	// Process hyphenated dirs first, then dotted dirs.
	hyphen, _ := filepath.Glob(filepath.Join(oldSkillsDir, "speckit-*"))
	sort.Strings(hyphen)
	dotted, _ := filepath.Glob(filepath.Join(oldSkillsDir, "speckit.*"))
	sort.Strings(dotted)
	legacyDirs := append(append([]string{}, hyphen...), dotted...)

	for _, legacyDir := range legacyDirs {
		if kimiIsSymlink(legacyDir) || !kimiIsDir(legacyDir) {
			continue
		}
		legacySkill := filepath.Join(legacyDir, "SKILL.md")
		// A symlinked SKILL.md is invalid: later read would follow it and
		// read content from outside the project.
		if kimiIsSymlink(legacySkill) || !kimiIsFile(legacySkill) {
			continue
		}

		targetName := kimiLegacyToTargetName(filepath.Base(legacyDir))
		if targetName == "" {
			continue
		}

		targetDir := filepath.Join(newSkillsDir, targetName)

		// Skip if the legacy dir is already the target dir.
		if resolveAbs(legacyDir) == resolveAbs(targetDir) {
			continue
		}

		if _, err := os.Stat(targetDir); err != nil {
			// Target does not exist (Path.exists() == False).
			_ = os.MkdirAll(filepath.Dir(targetDir), 0o777)
			if err := kimiMove(legacyDir, targetDir); err == nil {
				migratedCount++
			}
			continue
		}

		// Target exists — only remove legacy if SKILL.md is identical. Skip
		// when target dir or its SKILL.md is a symlink (or not a real dir/file).
		if kimiIsSymlink(targetDir) || !kimiIsDir(targetDir) {
			continue
		}
		targetSkill := filepath.Join(targetDir, "SKILL.md")
		if kimiIsSymlink(targetSkill) || !kimiIsFile(targetSkill) {
			continue
		}
		targetBytes, terr := os.ReadFile(targetSkill)
		legacyBytes, lerr := os.ReadFile(legacySkill)
		if terr != nil || lerr != nil {
			continue
		}
		if bytes.Equal(targetBytes, legacyBytes) {
			hasExtra := false
			entries, err := os.ReadDir(legacyDir)
			if err != nil {
				continue
			}
			for _, child := range entries {
				if child.Name() != "SKILL.md" {
					hasExtra = true
					break
				}
			}
			if !hasExtra {
				if err := os.RemoveAll(legacyDir); err == nil {
					removedCount++
				}
			}
		}
	}

	// Remove the legacy skills directory if it is now empty.
	_ = os.Remove(oldSkillsDir)

	return migratedCount, removedCount
}

// kimiLegacyToTargetName ports _legacy_to_target_name: convert a legacy skill
// directory name to the modern hyphenated form.
func kimiLegacyToTargetName(legacyName string) string {
	if strings.HasPrefix(legacyName, "speckit-") {
		return legacyName
	}
	if strings.HasPrefix(legacyName, "speckit.") {
		suffix := legacyName[len("speckit."):]
		if suffix != "" {
			return "speckit-" + strings.ReplaceAll(suffix, ".", "-")
		}
	}
	return ""
}

// kimiIsSpeckitGeneratedSkill ports _is_speckit_generated_skill: true when
// skill_dir contains a Speckit-generated SKILL.md (per metadata frontmatter).
func kimiIsSpeckitGeneratedSkill(skillDir string) bool {
	skillFile := filepath.Join(skillDir, "SKILL.md")
	// A symlinked SKILL.md is never treated as Speckit-generated.
	if kimiIsSymlink(skillFile) || !kimiIsFile(skillFile) {
		return false
	}

	raw, err := os.ReadFile(skillFile)
	if err != nil {
		return false
	}
	content := string(raw)

	if !strings.HasPrefix(content, "---") {
		return false
	}

	parts := strings.SplitN(content, "---", 3)
	if len(parts) < 3 {
		return false
	}

	var frontmatter map[string]any
	if err := yaml.Unmarshal([]byte(parts[1]), &frontmatter); err != nil {
		return false
	}
	if frontmatter == nil {
		return false
	}

	metadataRaw, ok := frontmatter["metadata"]
	if !ok {
		metadataRaw = map[string]any{}
	}
	metadata, ok := metadataRaw.(map[string]any)
	if !ok {
		return false
	}

	author, _ := metadata["author"].(string)
	source, sourceOK := metadata["source"].(string)
	return author == "github-spec-kit" &&
		sourceOK && strings.HasPrefix(source, "templates/commands/")
}

// kimiMigrateLegacyKimiDottedSkills ports the _migrate_legacy_kimi_dotted_skills
// compatibility shim: migrate legacy dotted skill dirs in place.
func kimiMigrateLegacyKimiDottedSkills(skillsDir string) (int, int) {
	return kimiMigrateLegacyKimiSkillsDir(skillsDir, skillsDir)
}

// kimiMove ports shutil.move for the migration: rename with a copy-then-remove
// fallback across filesystems.
func kimiMove(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := kimiCopyPath(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// kimiCopyPath recursively copies a real file or directory tree.
func kimiCopyPath(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		if err := os.MkdirAll(dst, fi.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := kimiCopyPath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, fi.Mode().Perm())
}
