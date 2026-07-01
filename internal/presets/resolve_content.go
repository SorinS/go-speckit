package presets

import (
	"path/filepath"
	"strings"

	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/util"
)

// resolveWithSource ports PresetResolver.resolve_with_source. Returns a map with
// "path" and "source", or nil when unresolved.
func (r *PresetResolver) resolveWithSource(templateName, templateType string) map[string]string {
	resolved := r.resolve(templateName, templateType, false)
	if resolved == nil {
		return nil
	}
	resolvedStr := resolved.path

	if strings.Contains(resolvedStr, r.overridesDir) {
		return map[string]string{"path": resolvedStr, "source": "project override"}
	}

	if strings.Contains(resolvedStr, r.presetsDir) && pathExists(r.presetsDir) {
		registry := NewPresetRegistry(r.presetsDir)
		for _, e := range registry.listByPriority(false) {
			packDir := filepath.Join(r.presetsDir, e.ID)
			if pathIsRelativeTo(resolvedStr, packDir) {
				version := "?"
				if meta := registry.get(e.ID); meta != nil {
					if v := asString(meta.GetOr("version", nil)); v != "" {
						version = v
					}
				}
				return map[string]string{"path": resolvedStr, "source": e.ID + " v" + version}
			}
		}
	}

	for _, e := range r.getAllExtensionsByPriority() {
		extDir := filepath.Join(r.extensionsDir, e.extID)
		if !isDir(extDir) {
			continue
		}
		if pathIsRelativeTo(resolvedStr, extDir) {
			if e.meta != nil {
				version := "?"
				if v := asString(e.meta.GetOr("version", nil)); v != "" {
					version = v
				}
				return map[string]string{"path": resolvedStr, "source": "extension:" + e.extID + " v" + version}
			}
			return map[string]string{"path": resolvedStr, "source": "extension:" + e.extID + " (unregistered)"}
		}
	}

	return map[string]string{"path": resolvedStr, "source": "core"}
}

// resolveContent ports PresetResolver.resolve_content: it walks the priority
// stack and composes content per the layer strategies. found=false models the
// Python None result; a non-nil error models a raised PresetValidationError
// (wrap strategy missing its placeholder) or an unreadable layer.
func (r *PresetResolver) resolveContent(templateName, templateType string) (content string, found bool, err error) {
	layers := r.collectAllLayers(templateName, templateType)
	if len(layers) == 0 {
		return "", false, nil
	}

	if layers[0].strategy == "replace" {
		c, rerr := layers[0].ref.readText()
		if rerr != nil {
			return "", false, rerr
		}
		return c, true, nil
	}

	reversed := make([]layerInfo, len(layers))
	for i := range layers {
		reversed[len(layers)-1-i] = layers[i]
	}

	baseLayerIdx := -1
	for idx, layer := range layers {
		if layer.strategy == "replace" {
			baseLayerIdx = idx
			break
		}
	}
	if baseLayerIdx == -1 {
		return "", false, nil
	}

	baseReversedIdx := len(layers) - 1 - baseLayerIdx
	base, rerr := layers[baseLayerIdx].ref.readText()
	if rerr != nil {
		return "", false, rerr
	}
	content = base
	startIdx := baseReversedIdx + 1

	isCommand := templateType == "command"
	var topFM *string
	var baseFM *string

	if isCommand {
		fm, body := splitFrontmatterFenced(content)
		if fm != nil {
			topFM = fm
			baseFM = fm
			content = body
		}
	}

	for _, layer := range reversed[startIdx:] {
		layerContent, lerr := layer.ref.readText()
		if lerr != nil {
			return "", false, lerr
		}
		strategy := layer.strategy

		if isCommand {
			fm, layerBody := splitFrontmatterFenced(layerContent)
			layerContent = layerBody
			if strategy == "replace" {
				topFM = fm
				baseFM = fm
			} else if fm != nil {
				topFM = fm
			}
		}

		switch strategy {
		case "replace":
			content = layerContent
		case "prepend":
			content = layerContent + "\n\n" + content
		case "append":
			content = content + "\n\n" + layerContent
		case "wrap":
			placeholder := "{CORE_TEMPLATE}"
			if templateType == "script" {
				placeholder = "$CORE_SCRIPT"
			}
			if !strings.Contains(layerContent, placeholder) {
				return "", false, newPresetValidationError(
					"Wrap strategy in '" + layer.source + "' is missing the " + placeholder +
						" placeholder. The wrapper must contain " + placeholder +
						" to indicate where the lower-priority content should be inserted.")
			}
			content = strings.ReplaceAll(layerContent, placeholder, content)
		}
	}

	if isCommand && topFM != nil {
		topParsed := parseFMBlockYAML(*topFM)
		if baseFM != nil && *baseFM != *topFM {
			baseParsed := parseFMBlockYAML(*baseFM)
			for _, key := range []string{"scripts", "agent_scripts"} {
				if !topParsed.Has(key) && baseParsed.Has(key) {
					v, _ := baseParsed.Get(key)
					topParsed.Set(key, v)
				}
			}
		}
		topParsed.Delete("strategy")

		if topParsed.Len() > 0 {
			rebuilt := "---\n" + util.DumpFrontmatter(topParsed) + "\n---"
			content = rebuilt + "\n\n" + content
		}
	}

	return content, true, nil
}

// splitFrontmatterFenced ports the line-based _split_frontmatter helper. It
// returns (fmBlockWithFences, body); the first result is nil when there is no
// leading fenced frontmatter.
func splitFrontmatterFenced(text string) (*string, string) {
	lines := splitKeepEnds(text)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return nil, text
	}
	fenceEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r\n") == "---" {
			fenceEnd = i
			break
		}
	}
	if fenceEnd == -1 {
		return nil, text
	}
	fmBlock := strings.TrimRight(strings.Join(lines[:fenceEnd+1], ""), "\r\n")
	body := strings.Join(lines[fenceEnd+1:], "")
	return &fmBlock, body
}

// parseFMBlockYAML ports the _parse_fm_yaml helper: parse the interior of a
// frontmatter block (between the --- fences) into an ordered map.
func parseFMBlockYAML(fmBlock string) *registrar.OrderedMap {
	lines := strings.Split(fmBlock, "\n")
	var yamlLines []string
	if len(lines) >= 2 {
		yamlLines = lines[1 : len(lines)-1]
	}
	return parseYAMLToOM(strings.Join(yamlLines, "\n"))
}
