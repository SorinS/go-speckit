// This file ports src/specify_cli/integration_scaffold.py: developer helpers for
// scaffolding built-in integrations. It generates a minimal Python integration
// package plus a test skeleton inside the Spec Kit source checkout, guarding
// against symlink escapes and refusing to overwrite existing files.
//
// This is a developer command that writes Python source text; the generated
// strings are reproduced verbatim from the Python original.
package intstate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// IntegrationScaffoldResult ports the frozen dataclass of the same name: the
// files and next steps produced by an integration scaffold run. Paths are
// absolute filesystem paths.
type IntegrationScaffoldResult struct {
	Key             string
	PackageName     string
	ClassName       string
	IntegrationFile string
	TestFile        string
	NextSteps       []string
}

// _IntegrationTemplate → integrationTemplate.
type integrationTemplate struct {
	baseClass       string
	commandsSubdir  string
	registrarFormat string
	args            string
	extension       string
}

var scaffoldKeyRe = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)

var scaffoldTemplates = map[string]integrationTemplate{
	"markdown": {
		baseClass:       "MarkdownIntegration",
		commandsSubdir:  "commands",
		registrarFormat: "markdown",
		args:            "$ARGUMENTS",
		extension:       ".md",
	},
	"toml": {
		baseClass:       "TomlIntegration",
		commandsSubdir:  "commands",
		registrarFormat: "toml",
		args:            "{{args}}",
		extension:       ".toml",
	},
	"yaml": {
		baseClass:       "YamlIntegration",
		commandsSubdir:  "recipes",
		registrarFormat: "yaml",
		args:            "{{args}}",
		extension:       ".yaml",
	},
	"skills": {
		baseClass:       "SkillsIntegration",
		commandsSubdir:  "skills",
		registrarFormat: "markdown",
		args:            "$ARGUMENTS",
		extension:       "/SKILL.md",
	},
}

// SupportedIntegrationScaffoldTypes ports supported_integration_scaffold_types:
// return supported scaffold template names, sorted.
func SupportedIntegrationScaffoldTypes() []string {
	names := make([]string, 0, len(scaffoldTemplates))
	for name := range scaffoldTemplates {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// _clean_key → cleanScaffoldKey.
func cleanScaffoldKey(key string) (string, error) {
	clean := strings.TrimSpace(key)
	if !scaffoldKeyRe.MatchString(clean) {
		return "", errors.New(
			"Integration key must be lowercase kebab-case, for example 'my-agent'.")
	}
	return clean, nil
}

// _package_name → packageName.
func packageName(key string) string {
	return strings.ReplaceAll(key, "-", "_")
}

// _class_name → className.
func className(key string) string {
	var b strings.Builder
	for _, part := range strings.Split(key, "-") {
		b.WriteString(pyCapitalize(part))
	}
	b.WriteString("Integration")
	return b.String()
}

// _display_name → displayName.
func displayName(key string) string {
	parts := strings.Split(key, "-")
	capped := make([]string, len(parts))
	for i, part := range parts {
		capped[i] = pyCapitalize(part)
	}
	return strings.Join(capped, " ")
}

// pyCapitalize mimics str.capitalize(): first character upper-cased, remainder
// lower-cased.
func pyCapitalize(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + strings.ToLower(string(r[1:]))
}

// _integration_content → integrationContent.
func integrationContent(key, class, integrationType string) string {
	template := scaffoldTemplates[integrationType]
	display := displayName(key)
	folder := "." + key + "/"
	commandsDir := folder + template.commandsSubdir
	return fmt.Sprintf(`"""%s integration."""

from ..base import %s


class %s(%s):
    key = "%s"
    config = {
        "name": "%s",
        "folder": "%s",
        "commands_subdir": "%s",
        "install_url": None,
        "requires_cli": False,
    }
    registrar_config = {
        "dir": "%s",
        "format": "%s",
        "args": "%s",
        "extension": "%s",
    }
    multi_install_safe = False
`,
		display, template.baseClass,
		class, template.baseClass,
		key,
		display,
		folder,
		template.commandsSubdir,
		commandsDir,
		template.registrarFormat,
		template.args,
		template.extension,
	)
}

// _test_content → testContent.
func testContent(key, class, integrationType string) string {
	template := scaffoldTemplates[integrationType]
	display := displayName(key)
	pkg := packageName(key)
	commandsDir := "." + key + "/" + template.commandsSubdir
	return fmt.Sprintf(`"""Tests for the %s integration."""

from specify_cli.integrations.%s import %s
from specify_cli.integrations.base import %s


def test_metadata():
    integration = %s()

    assert isinstance(integration, %s)
    assert integration.key == "%s"
    assert integration.config["name"] == "%s"
    assert integration.config["folder"] == ".%s/"
    assert integration.config["commands_subdir"] == "%s"
    assert integration.config["requires_cli"] is False
    assert integration.registrar_config["dir"] == "%s"
    assert integration.registrar_config["format"] == "%s"
    assert integration.registrar_config["args"] == "%s"
    assert integration.registrar_config["extension"] == "%s"
    assert integration.multi_install_safe is False
`,
		key,
		pkg, class,
		template.baseClass,
		class,
		template.baseClass,
		key,
		display,
		key,
		template.commandsSubdir,
		commandsDir,
		template.registrarFormat,
		template.args,
		template.extension,
	)
}

// _is_spec_kit_repo_root → isSpecKitRepoRoot.
func isSpecKitRepoRoot(projectRoot string) bool {
	return isFilePath(filepath.Join(projectRoot, "pyproject.toml")) &&
		isFilePath(filepath.Join(projectRoot, "src", "specify_cli", "__init__.py")) &&
		isDirPath(filepath.Join(projectRoot, "src", "specify_cli", "integrations")) &&
		isFilePath(filepath.Join(projectRoot, "src", "specify_cli", "integrations", "__init__.py")) &&
		isDirPath(filepath.Join(projectRoot, "tests", "integrations"))
}

// _assert_safe_scaffold_target → assertSafeScaffoldTarget.
//
// Refuse to scaffold through a symlinked path that could escape the repo: walk
// each component of target under projectRoot and reject any existing symlink,
// then confirm the write destination still resolves inside the repository root.
func assertSafeScaffoldTarget(projectRoot, target string) error {
	rel, ok := lexicalRel(target, projectRoot)
	if !ok {
		return fmt.Errorf("Refusing to scaffold outside the repository root: %s", target)
	}

	current := projectRoot
	for _, part := range pathParts(rel) {
		current = filepath.Join(current, part)
		if isSymlinkPath(current) {
			label, _ := lexicalRel(current, projectRoot)
			return fmt.Errorf("Refusing to scaffold through symlinked path: %s", filepath.ToSlash(label))
		}
	}

	rootResolved := resolveStrictFalse(projectRoot)
	parentResolved := resolveStrictFalse(filepath.Dir(target))
	if _, ok := lexicalRel(parentResolved, rootResolved); !ok {
		return fmt.Errorf("Refusing to scaffold outside the repository root: %s", target)
	}
	return nil
}

// ScaffoldIntegration ports scaffold_integration: create a minimal built-in
// integration package and test skeleton.
func ScaffoldIntegration(projectRoot, key, integrationType string) (*IntegrationScaffoldResult, error) {
	cleanKey, err := cleanScaffoldKey(key)
	if err != nil {
		return nil, err
	}
	normalizedType := strings.ToLower(strings.TrimSpace(integrationType))
	if _, ok := scaffoldTemplates[normalizedType]; !ok {
		supported := strings.Join(SupportedIntegrationScaffoldTypes(), ", ")
		return nil, fmt.Errorf(
			"Unsupported integration type '%s'. Use one of: %s.", normalizedType, supported)
	}

	integrationsRoot := filepath.Join(projectRoot, "src", "specify_cli", "integrations")
	testsRoot := filepath.Join(projectRoot, "tests", "integrations")
	if !isSpecKitRepoRoot(projectRoot) {
		return nil, errors.New("Run this command from the Spec Kit repository root.")
	}

	pkg := packageName(cleanKey)
	class := className(cleanKey)
	integrationDir := filepath.Join(integrationsRoot, pkg)
	integrationFile := filepath.Join(integrationDir, "__init__.py")
	testFile := filepath.Join(testsRoot, "test_integration_"+pkg+".py")

	for _, target := range []string{integrationFile, testFile} {
		if err := assertSafeScaffoldTarget(projectRoot, target); err != nil {
			return nil, err
		}
	}

	var existing []string
	for _, path := range []string{integrationFile, testFile} {
		if existsPath(path) {
			existing = append(existing, path)
		}
	}
	if len(existing) > 0 {
		labels := make([]string, len(existing))
		for i, path := range existing {
			rel, _ := lexicalRel(path, projectRoot)
			labels[i] = filepath.ToSlash(rel)
		}
		return nil, fmt.Errorf(
			"Refusing to overwrite existing scaffold file(s): %s", strings.Join(labels, ", "))
	}

	createdIntegrationDir := !existsPath(integrationDir)
	writeErr := func() error {
		if err := os.Mkdir(integrationDir, 0o777); err != nil && !os.IsExist(err) {
			return err
		}
		if err := os.WriteFile(
			integrationFile,
			[]byte(integrationContent(cleanKey, class, normalizedType)),
			0o666,
		); err != nil {
			return err
		}
		if err := os.WriteFile(
			testFile,
			[]byte(testContent(cleanKey, class, normalizedType)),
			0o666,
		); err != nil {
			return err
		}
		return nil
	}()
	if writeErr != nil {
		for _, path := range []string{testFile, integrationFile} {
			if isFilePath(path) || isSymlinkPath(path) {
				_ = os.Remove(path)
			}
		}
		if createdIntegrationDir {
			_ = os.Remove(integrationDir)
		}
		return nil, writeErr
	}

	nextSteps := []string{
		fmt.Sprintf("Register %s in src/specify_cli/integrations/__init__.py.", class),
		"Review config metadata, install_url, requires_cli, and multi_install_safe.",
		fmt.Sprintf("Run pytest tests/integrations/test_integration_%s.py -v.", pkg),
	}
	return &IntegrationScaffoldResult{
		Key:             cleanKey,
		PackageName:     pkg,
		ClassName:       class,
		IntegrationFile: integrationFile,
		TestFile:        testFile,
		NextSteps:       nextSteps,
	}, nil
}
