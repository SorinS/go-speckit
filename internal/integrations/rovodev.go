// This file ports src/specify_cli/integrations/rovodev/__init__.py —
// RovodevIntegration (Atlassian Rovo Dev via `acli rovodev`). It extends the
// skills layout with prompt wrappers under .rovodev/prompts/ and a merged
// prompts.yml manifest.
package integrations

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/integrations/manifest"
	"gopkg.in/yaml.v3"
)

// RovodevIntegration ports rovodev.RovodevIntegration: SkillsIntegration plus
// prompt-wrapper and prompts.yml generation, dispatching through `acli rovodev`.
type RovodevIntegration struct {
	SkillsIntegration
}

func init() {
	RegisterOverride("rovodev", func(m *agents.IntegrationMeta) Integration {
		return &RovodevIntegration{SkillsIntegration{Base{Info: m}}}
	})
}

// -- CLI dispatch ------------------------------------------------------------

// resolveExecutable ports RovodevIntegration._resolve_executable: honour the
// SPECKIT_INTEGRATION_ROVODEV_EXECUTABLE override, else fall back to "acli"
// (not the key) because RovoDev is invoked as `acli rovodev …`.
func (r *RovodevIntegration) resolveExecutable() string {
	envName := "SPECKIT_INTEGRATION_" + envKeySegment(r.Info.Key) + "_EXECUTABLE"
	override := strings.TrimSpace(os.Getenv(envName))
	if override != "" {
		return override
	}
	return "acli"
}

// BuildExecArgs ports RovodevIntegration.build_exec_args: non-interactive
// `acli rovodev run <prompt>`, with output_json mapped to --output-schema. The
// model override is intentionally ignored (matching the Python adapter).
func (r *RovodevIntegration) BuildExecArgs(prompt, model string, outputJSON bool) []string {
	_ = model
	args := []string{r.resolveExecutable(), "rovodev", "run", prompt}
	args = r.applyExtraArgsEnvVar(args)
	if outputJSON {
		args = append(args,
			"--output-schema",
			`{"type": "object", "properties": {"result": {"type": "string"}}}`,
		)
	}
	return args
}

// -- Prompt wrapper + manifest generation ------------------------------------

// rovodevRenderPromptWrapper ports RovodevIntegration._render_prompt_wrapper.
func rovodevRenderPromptWrapper(skillName string) string {
	return "use skill " + skillName + " $ARGUMENTS\n"
}

// generatePromptFiles ports RovodevIntegration._generate_prompt_files: create a
// thin prompt wrapper for each SKILL.md and return the created files plus the
// prompt manifest entries.
func (r *RovodevIntegration) generatePromptFiles(root string, m *manifest.IntegrationManifest, skillPaths []string) ([]string, []*yaml.Node, error) {
	promptsDir := filepath.Join(root, ".rovodev", "prompts")
	if err := os.MkdirAll(promptsDir, 0o777); err != nil {
		return nil, nil, err
	}

	var created []string
	var entries []*yaml.Node

	for _, skillPath := range skillPaths {
		if filepath.Base(skillPath) != "SKILL.md" {
			continue
		}
		skillName := filepath.Base(filepath.Dir(skillPath))
		if skillName == "" || skillName == "." || skillName == string(filepath.Separator) {
			continue
		}

		promptFilename := skillName + ".prompt.md"
		promptFile, err := WriteFileAndRecord(
			rovodevRenderPromptWrapper(skillName),
			filepath.Join(promptsDir, promptFilename),
			root, m,
		)
		if err != nil {
			return nil, nil, err
		}
		created = append(created, promptFile)

		entries = append(entries, rovodevGenEntry(
			skillName,
			"Invoke "+skillName+" skill",
			"prompts/"+promptFilename,
		))
	}

	return created, entries, nil
}

// mergePromptsManifest ports RovodevIntegration._merge_prompts_manifest: write
// prompts.yml, merging with any existing user entries. Returns "" when there
// are no generated entries (Python returns None).
func (r *RovodevIntegration) mergePromptsManifest(root string, m *manifest.IntegrationManifest, entries []*yaml.Node) (string, error) {
	if len(entries) == 0 {
		return "", nil
	}
	promptsYml := filepath.Join(root, ".rovodev", "prompts.yml")
	existing := rovodevReadPromptsYml(promptsYml)
	merged := rovodevMergePromptEntries(existing, entries)
	content := rovodevDumpPrompts(merged)
	return WriteFileAndRecord(content, promptsYml, root, m)
}

// Setup ports RovodevIntegration.setup: install skills, then prompt wrappers,
// then the merged prompts.yml manifest.
func (r *RovodevIntegration) Setup(self Integration, root string, m *manifest.IntegrationManifest, opts SetupOpts) ([]string, error) {
	created, err := r.SkillsIntegration.Setup(self, root, m, opts)
	if err != nil {
		return nil, err
	}

	promptFiles, promptEntries, err := r.generatePromptFiles(root, m, created)
	if err != nil {
		return nil, err
	}
	created = append(created, promptFiles...)

	manifestFile, err := r.mergePromptsManifest(root, m, promptEntries)
	if err != nil {
		return nil, err
	}
	if manifestFile != "" {
		created = append(created, manifestFile)
	}

	return created, nil
}

// -- prompts.yml read / merge / dump -----------------------------------------

// rovodevStrNode builds a plain-string scalar node (tag !!str).
func rovodevStrNode(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}

// rovodevGenEntry builds a generated prompt entry mapping node preserving the
// key order name, description, content_file (Python dict insertion order).
func rovodevGenEntry(name, description, contentFile string) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		rovodevStrNode("name"), rovodevStrNode(name),
		rovodevStrNode("description"), rovodevStrNode(description),
		rovodevStrNode("content_file"), rovodevStrNode(contentFile),
	}}
}

// rovodevReadPromptsYml ports RovodevIntegration._read_prompts_yml: return the
// existing prompt entries, or nil for a missing/malformed file or one without a
// prompts list. Each mapping item is collapsed on duplicate keys to mirror
// Python's dict(item).
func rovodevReadPromptsYml(path string) []*yaml.Node {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}

	var promptsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Kind == yaml.ScalarNode && root.Content[i].Value == "prompts" {
			promptsNode = root.Content[i+1]
		}
	}
	if promptsNode == nil || promptsNode.Kind != yaml.SequenceNode {
		return nil
	}

	var out []*yaml.Node
	for _, item := range promptsNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		out = append(out, rovodevCollapseMapping(item))
	}
	return out
}

// rovodevCollapseMapping mirrors dict(item): keep first key position, last value
// wins on duplicate keys.
func rovodevCollapseMapping(item *yaml.Node) *yaml.Node {
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	idx := map[string]int{}
	for j := 0; j+1 < len(item.Content); j += 2 {
		kn := item.Content[j]
		vn := item.Content[j+1]
		key := kn.Value
		if pos, ok := idx[key]; ok {
			out.Content[pos*2+1] = vn
		} else {
			idx[key] = len(out.Content) / 2
			out.Content = append(out.Content, kn, vn)
		}
	}
	return out
}

// rovodevEntryName ports entry.get("name", "") membership semantics: returns the
// string name and whether it is comparable to the generated (string) names. A
// present non-string name is not comparable; a missing name yields "" (a
// string, comparable but never matching the non-empty generated names).
func rovodevEntryName(entry *yaml.Node) (string, bool) {
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Kind == yaml.ScalarNode && entry.Content[i].Value == "name" {
			vn := entry.Content[i+1]
			if vn.Kind == yaml.ScalarNode && (vn.Tag == "!!str" || vn.Tag == "") {
				return vn.Value, true
			}
			return "", false
		}
	}
	return "", true
}

// rovodevMergePromptEntries ports RovodevIntegration._merge_prompt_entries:
// replace existing entries whose name matches a generated one in-place, keep
// user additions, and append new generated entries at the end.
func rovodevMergePromptEntries(existing, generated []*yaml.Node) []*yaml.Node {
	generatedByName := map[string]*yaml.Node{}
	for _, e := range generated {
		if n, ok := rovodevEntryName(e); ok && n != "" {
			generatedByName[n] = e
		}
	}

	var merged []*yaml.Node
	seen := map[string]bool{}

	for _, entry := range existing {
		if n, ok := rovodevEntryName(entry); ok {
			if g, found := generatedByName[n]; found {
				merged = append(merged, g)
				seen[n] = true
				continue
			}
		}
		merged = append(merged, entry)
	}

	for _, entry := range generated {
		n, _ := rovodevEntryName(entry)
		if !seen[n] {
			merged = append(merged, entry)
		}
	}

	return merged
}

// rovodevDumpPrompts reproduces yaml.safe_dump({"prompts": merged},
// default_flow_style=False, sort_keys=False, allow_unicode=True, width=10_000).
func rovodevDumpPrompts(merged []*yaml.Node) string {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: merged}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		rovodevStrNode("prompts"), seq,
	}}
	var b strings.Builder
	rovodevEmitMapping(root, 0, &b)
	return b.String()
}

// -- PyYAML-compatible block emitter (best_width = 10_000 ⇒ no folding) -------

// rovodevScalarStr renders a string value through PyYAML's scalar style chooser
// (see pyyaml.go), without the emitter-inserted leading space (the caller adds
// the single space after ':').
func rovodevScalarStr(value string) string {
	e := &pyEmitter{bestWidth: 10000, indent: 2, allowUnicode: true}
	e.whitespace = true
	e.indention = false
	switch chooseScalarStyle(value, e.allowUnicode) {
	case stylePlain:
		e.writePlain(value)
	case styleSingle:
		e.writeSingleQuoted(value)
	default:
		e.writeDoubleQuoted(value)
	}
	return e.b.String()
}

// rovodevScalarText renders a scalar node's value: strings via the style
// chooser, other resolved scalars (bool/int/float/null/…) as their plain
// representation.
func rovodevScalarText(node *yaml.Node) string {
	if node.Tag == "!!str" || node.Tag == "" {
		return rovodevScalarStr(node.Value)
	}
	if node.Tag == "!!null" && node.Value == "" {
		return "null"
	}
	return node.Value
}

// rovodevKeyText renders a mapping key node (always a scalar in our data).
func rovodevKeyText(node *yaml.Node) string {
	if node.Kind == yaml.ScalarNode && (node.Tag == "!!str" || node.Tag == "") {
		return rovodevScalarStr(node.Value)
	}
	if node.Kind == yaml.ScalarNode {
		return node.Value
	}
	return ""
}

// rovodevEmitMapping emits a block mapping; every line is indented `indent`
// spaces.
func rovodevEmitMapping(node *yaml.Node, indent int, b *strings.Builder) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		b.WriteString(strings.Repeat(" ", indent))
		b.WriteString(rovodevKeyText(node.Content[i]))
		b.WriteString(":")
		rovodevEmitValueAfterKey(node.Content[i+1], indent, b)
	}
}

// rovodevEmitMappingInline emits a block mapping whose first key follows a
// sequence "-" (already written); subsequent keys are indented `indent` spaces.
func rovodevEmitMappingInline(node *yaml.Node, indent int, b *strings.Builder) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if i == 0 {
			b.WriteString(" ")
		} else {
			b.WriteString(strings.Repeat(" ", indent))
		}
		b.WriteString(rovodevKeyText(node.Content[i]))
		b.WriteString(":")
		rovodevEmitValueAfterKey(node.Content[i+1], indent, b)
	}
}

// rovodevEmitSequence emits an (indentless) block sequence: each item's "-" is
// at `indent` spaces.
func rovodevEmitSequence(node *yaml.Node, indent int, b *strings.Builder) {
	for _, item := range node.Content {
		b.WriteString(strings.Repeat(" ", indent))
		b.WriteString("-")
		rovodevEmitValueAfterDash(item, indent, b)
	}
}

// rovodevEmitValueAfterKey emits the value following a "key:" indicator.
func rovodevEmitValueAfterKey(v *yaml.Node, indent int, b *strings.Builder) {
	switch v.Kind {
	case yaml.ScalarNode:
		b.WriteString(" ")
		b.WriteString(rovodevScalarText(v))
		b.WriteString("\n")
	case yaml.MappingNode:
		if len(v.Content) == 0 {
			b.WriteString(" {}\n")
			return
		}
		b.WriteString("\n")
		rovodevEmitMapping(v, indent+2, b)
	case yaml.SequenceNode:
		if len(v.Content) == 0 {
			b.WriteString(" []\n")
			return
		}
		b.WriteString("\n")
		rovodevEmitSequence(v, indent, b)
	default:
		b.WriteString(" \n")
	}
}

// rovodevEmitValueAfterDash emits the value following a sequence "-" indicator.
func rovodevEmitValueAfterDash(item *yaml.Node, indent int, b *strings.Builder) {
	switch item.Kind {
	case yaml.ScalarNode:
		b.WriteString(" ")
		b.WriteString(rovodevScalarText(item))
		b.WriteString("\n")
	case yaml.MappingNode:
		if len(item.Content) == 0 {
			b.WriteString(" {}\n")
			return
		}
		rovodevEmitMappingInline(item, indent+2, b)
	case yaml.SequenceNode:
		if len(item.Content) == 0 {
			b.WriteString(" []\n")
			return
		}
		b.WriteString("\n")
		rovodevEmitSequence(item, indent+2, b)
	default:
		b.WriteString(" \n")
	}
}
