package intcatalog

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// readConfigForWrite reads and parses an existing catalog config file, returning
// both the Python-typed value tree (for validation / error messages) and a
// yaml.v3 root mapping node (for the order-preserving on-disk rewrite). It
// mirrors the shared read/parse/type-check prologue of add_catalog /
// remove_catalog.
func (c *IntegrationCatalog) readConfigForWrite(configPath string) (*orderedObject, *yaml.Node, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err)}
	}
	dataAny, err := yamlSafeLoad(raw)
	if err != nil {
		return nil, nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to read catalog config %s: %s", configPath, err)}
	}
	if dataAny == nil {
		dataAny = newOrderedObject()
	}
	dataObj, ok := dataAny.(*orderedObject)
	if !ok {
		return nil, nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Catalog config file %s is corrupted (expected a mapping).", configPath)}
	}

	var doc yaml.Node
	_ = yaml.Unmarshal(raw, &doc)
	var root *yaml.Node
	if doc.Kind == 0 || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		root = newMappingNode()
	} else {
		root = doc.Content[0]
	}
	return dataObj, root, nil
}

// catalogsAsList returns data.get("catalogs", []) as a []any, reporting the
// Python "must be a list" validation error when the value is present but not a
// list.
func catalogsAsList(dataObj *orderedObject, configPath string) ([]any, error) {
	v, has := dataObj.Get("catalogs")
	if !has {
		return []any{}, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, &IntegrationValidationError{Message: fmt.Sprintf(
			"Catalog config %s has invalid 'catalogs' value: must be a list.", configPath)}
	}
	return list, nil
}

// AddCatalog adds a catalog source to the project-level config file.
//
// The URL is normalized (whitespace stripped) and validated before being
// written. Duplicate URLs are rejected. Priority is derived as max(existing)+1 so
// the new entry sorts last in the resolution order. An empty name (or one that is
// blank after stripping) is replaced with a generated catalog-N name.
func (c *IntegrationCatalog) AddCatalog(urlStr, name string) error {
	urlStr = strings.TrimSpace(urlStr)
	if urlStr == "" {
		return &IntegrationValidationError{Message: "Catalog URL must be non-empty."}
	}
	// _validate_catalog_url raises the base IntegrationCatalogError, which is not
	// re-wrapped here for the new URL (unlike the existing-entry checks below).
	if err := validateCatalogURL(urlStr); err != nil {
		return err
	}
	configPath := filepath.Join(c.ProjectRoot, ".specify", configFilename)

	dataObj := newOrderedObject()
	dataObj.Set("catalogs", []any{})
	root := newMappingNode()
	if pathExists(configPath) {
		var err error
		dataObj, root, err = c.readConfigForWrite(configPath)
		if err != nil {
			return err
		}
	}

	catalogs, err := catalogsAsList(dataObj, configPath)
	if err != nil {
		return err
	}

	// Validate each existing entry before mutating anything (fail fast).
	var existingPriorities []int
	validCatalogCount := 0
	for idx, item := range catalogs {
		cat, ok := item.(*orderedObject)
		if !ok {
			return &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog entry at index %d in %s: expected a mapping, got %s.",
				idx, configPath, pyTypeName(item))}
		}
		existingURL := strings.TrimSpace(pyStrGet(cat, "url", ""))
		if existingURL == "" {
			continue
		}
		if verr := validateCatalogURL(existingURL); verr != nil {
			return &IntegrationValidationError{Message: fmt.Sprintf(
				"Invalid catalog entry at index %d in %s: %s", idx, configPath, verr)}
		}
		if existingURL == urlStr {
			return &IntegrationValidationError{Message: fmt.Sprintf(
				"Catalog URL already configured: %s", urlStr)}
		}
		validCatalogCount++
		if rawPriority, has := cat.Get("priority"); has {
			if _, isBool := rawPriority.(bool); isBool {
				return &IntegrationValidationError{Message: fmt.Sprintf(
					"Invalid catalog entry at index %d in %s: 'priority' must be an integer, got %s.",
					idx, configPath, pyTypeName(rawPriority))}
			}
			normalized, ok := pyInt(rawPriority)
			if !ok {
				return &IntegrationValidationError{Message: fmt.Sprintf(
					"Invalid catalog entry at index %d in %s: 'priority' must be an integer, got %s.",
					idx, configPath, pyRepr(rawPriority))}
			}
			existingPriorities = append(existingPriorities, normalized)
		} else {
			existingPriorities = append(existingPriorities, idx+1)
		}
	}

	maxPriority := 0
	for _, p := range existingPriorities {
		if p > maxPriority {
			maxPriority = p
		}
	}
	normalizedName := strings.TrimSpace(name)
	generatedName := fmt.Sprintf("catalog-%d", validCatalogCount+1)
	entryName := normalizedName
	if entryName == "" {
		entryName = generatedName
	}

	// Append the new entry to the node tree so existing entries pass through.
	catNode := mappingGet(root, "catalogs")
	if catNode == nil || catNode.Kind != yaml.SequenceNode {
		catNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mappingSet(root, "catalogs", catNode)
	}
	catNode.Content = append(catNode.Content, newCatalogEntryNode(entryName, urlStr, maxPriority+1))

	out, err := yaml.Marshal(root)
	if err != nil {
		return &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		return &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to write catalog config %s: %s", configPath, err)}
	}
	if err := os.WriteFile(configPath, out, 0o644); err != nil {
		return &IntegrationValidationError{Message: fmt.Sprintf(
			"Failed to write catalog config %s: %s", configPath, err)}
	}
	return nil
}

// isRemovableCatalogEntry mirrors _is_removable_catalog_entry: a mapping whose
// url is present, non-null, and non-blank after stripping.
func isRemovableCatalogEntry(item any) bool {
	cat, ok := item.(*orderedObject)
	if !ok {
		return false
	}
	rawURL, has := cat.Get("url")
	if !has || rawURL == nil {
		return false
	}
	return strings.TrimSpace(pyStr(rawURL)) != ""
}

// RemoveCatalog removes a catalog source by 0-based index (in the same display
// order as `integration catalog list`, i.e. sorted ascending by priority with
// missing priority defaulting to yaml_index+1). It returns the removed catalog's
// name.
func (c *IntegrationCatalog) RemoveCatalog(index int) (string, error) {
	configPath := filepath.Join(c.ProjectRoot, ".specify", configFilename)
	if !pathExists(configPath) {
		return "", &IntegrationValidationError{Message: "No catalog config file found."}
	}

	dataObj, root, err := c.readConfigForWrite(configPath)
	if err != nil {
		return "", err
	}

	catalogs, err := catalogsAsList(dataObj, configPath)
	if err != nil {
		return "", err
	}
	if len(catalogs) == 0 {
		return "", &IntegrationValidationError{Message: "Catalog config contains no catalog entries."}
	}

	// Map displayed index -> raw YAML index using the same priority defaulting as
	// _load_catalog_config. Stay tolerant here (no new validation errors).
	type priPair struct{ priority, yamlIdx int }
	var pairs []priPair
	for yamlIdx, item := range catalogs {
		if !isRemovableCatalogEntry(item) {
			continue
		}
		cat := item.(*orderedObject)
		priority := yamlIdx + 1
		if rawPriority, has := cat.Get("priority"); has {
			if _, isBool := rawPriority.(bool); isBool {
				priority = yamlIdx + 1
			} else if n, ok := pyInt(rawPriority); ok {
				priority = n
			} else {
				priority = yamlIdx + 1
			}
		}
		pairs = append(pairs, priPair{priority, yamlIdx})
	}
	if len(pairs) == 0 {
		return "", &IntegrationValidationError{Message: "Catalog config contains no removable catalog entries."}
	}
	// Stable sort: ties keep their YAML order, matching list-view ordering.
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].priority < pairs[j].priority })

	if index < 0 || index >= len(pairs) {
		return "", &IntegrationValidationError{Message: fmt.Sprintf(
			"Catalog index %d out of range (0-%d).", index, len(pairs)-1)}
	}

	targetYamlIdx := pairs[index].yamlIdx
	removed := catalogs[targetYamlIdx]

	// Determine whether any removable entry remains after removing the target.
	anyRemaining := false
	for i, item := range catalogs {
		if i == targetYamlIdx {
			continue
		}
		if isRemovableCatalogEntry(item) {
			anyRemaining = true
			break
		}
	}

	if anyRemaining {
		catNode := mappingGet(root, "catalogs")
		if catNode != nil && catNode.Kind == yaml.SequenceNode && targetYamlIdx < len(catNode.Content) {
			catNode.Content = append(catNode.Content[:targetYamlIdx:targetYamlIdx], catNode.Content[targetYamlIdx+1:]...)
		}
		out, err := yaml.Marshal(root)
		if err != nil {
			return "", &IntegrationValidationError{Message: fmt.Sprintf(
				"Failed to write catalog config %s: %s", configPath, err)}
		}
		if err := os.WriteFile(configPath, out, 0o644); err != nil {
			return "", &IntegrationValidationError{Message: fmt.Sprintf(
				"Failed to write catalog config %s: %s", configPath, err)}
		}
	} else {
		// Removing the final entry: delete the config file so the project falls
		// back to built-in defaults.
		if err := os.Remove(configPath); err != nil && !os.IsNotExist(err) {
			return "", &IntegrationValidationError{Message: fmt.Sprintf(
				"Failed to delete catalog config %s: %s", configPath, err)}
		}
	}

	fallbackName := fmt.Sprintf("catalog-%d", index+1)
	if cat, ok := removed.(*orderedObject); ok {
		if v, has := cat.Get("name"); has && v != nil {
			if n := strings.TrimSpace(pyStr(v)); n != "" {
				return n, nil
			}
		}
		if v, has := cat.Get("url"); has && v != nil {
			if u := strings.TrimSpace(pyStr(v)); u != "" {
				return u, nil
			}
		}
	}
	return fallbackName, nil
}
