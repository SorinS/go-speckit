package intcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// IntegrationDescriptorError is raised when an integration.yml descriptor is
// invalid (Python IntegrationDescriptorError).
type IntegrationDescriptorError struct{ Message string }

func (e *IntegrationDescriptorError) Error() string { return e.Message }

// ---------------------------------------------------------------------------
// IntegrationDescriptor
// ---------------------------------------------------------------------------

const descriptorSchemaVersion = "1.0"

var descriptorRequiredTopLevel = []string{"schema_version", "integration", "requires", "provides"}

// IntegrationDescriptor loads and validates an integration.yml descriptor.
type IntegrationDescriptor struct {
	Path string
	Data *orderedObject
}

// NewIntegrationDescriptor loads and validates the descriptor at descriptorPath.
func NewIntegrationDescriptor(descriptorPath string) (*IntegrationDescriptor, error) {
	data, err := descriptorLoad(descriptorPath)
	if err != nil {
		return nil, err
	}
	d := &IntegrationDescriptor{Path: descriptorPath, Data: data}
	if err := d.validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// descriptorLoad reads and parses the descriptor file. The parsed root is stored
// as an *orderedObject when it is a mapping; a non-mapping root is deferred to
// validate (which reports the precise "must be a YAML mapping" error).
func descriptorLoad(path string) (*orderedObject, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &IntegrationDescriptorError{Message: fmt.Sprintf("Descriptor not found: %s", path)}
		}
		return nil, &IntegrationDescriptorError{Message: fmt.Sprintf("Unable to read descriptor %s: %s", path, err)}
	}
	dataAny, err := yamlSafeLoad(raw)
	if err != nil {
		return nil, &IntegrationDescriptorError{Message: fmt.Sprintf("Invalid YAML in %s: %s", path, err)}
	}
	// yaml.safe_load(fh) or {} — a falsy result (None/empty) becomes {}.
	if !pyBool(dataAny) {
		return newOrderedObject(), nil
	}
	// A non-mapping root is kept as a sentinel so validate can report its type.
	if o, ok := dataAny.(*orderedObject); ok {
		return o, nil
	}
	return &orderedObject{nonMappingRoot: dataAny, values: map[string]any{}}, nil
}

// validate ports IntegrationDescriptor._validate.
func (d *IntegrationDescriptor) validate() error {
	if d.Data.nonMappingRoot != nil {
		return &IntegrationDescriptorError{Message: fmt.Sprintf(
			"Descriptor root must be a YAML mapping, got %s", pyTypeName(d.Data.nonMappingRoot))}
	}
	data := d.Data
	for _, field := range descriptorRequiredTopLevel {
		if !data.Has(field) {
			return &IntegrationDescriptorError{Message: "Missing required field: " + field}
		}
	}

	schemaVersion, _ := data.Get("schema_version")
	if s, ok := schemaVersion.(string); !ok || s != descriptorSchemaVersion {
		return &IntegrationDescriptorError{Message: fmt.Sprintf(
			"Unsupported schema version: %s (expected %s)", pyStr(schemaVersion), descriptorSchemaVersion)}
	}

	integV, _ := data.Get("integration")
	integ, ok := integV.(*orderedObject)
	if !ok {
		return &IntegrationDescriptorError{Message: "'integration' must be a mapping"}
	}
	for _, field := range []string{"id", "name", "version", "description"} {
		v, has := integ.Get(field)
		if !has {
			return &IntegrationDescriptorError{Message: "Missing integration." + field}
		}
		if _, isStr := v.(string); !isStr {
			return &IntegrationDescriptorError{Message: fmt.Sprintf(
				"integration.%s must be a string, got %s", field, pyTypeName(v))}
		}
	}

	idV, _ := integ.Get("id")
	id := idV.(string)
	if !integrationIDRE.MatchString(id) {
		return &IntegrationDescriptorError{Message: fmt.Sprintf(
			"Invalid integration ID '%s': must be lowercase alphanumeric with hyphens only", id)}
	}

	versionV, _ := integ.Get("version")
	version := versionV.(string)
	if !isValidPEP440(version) {
		return &IntegrationDescriptorError{Message: fmt.Sprintf("Invalid version '%s'", version)}
	}

	requiresV, _ := data.Get("requires")
	requires, ok := requiresV.(*orderedObject)
	if !ok {
		return &IntegrationDescriptorError{Message: "'requires' must be a mapping"}
	}
	if !requires.Has("speckit_version") {
		return &IntegrationDescriptorError{Message: "Missing requires.speckit_version"}
	}
	sv, _ := requires.Get("speckit_version")
	if s, ok := sv.(string); !ok || strings.TrimSpace(s) == "" {
		return &IntegrationDescriptorError{Message: "requires.speckit_version must be a non-empty string"}
	}
	if toolsV, has := requires.Get("tools"); has && toolsV != nil {
		tools, ok := toolsV.([]any)
		if !ok {
			return &IntegrationDescriptorError{Message: "requires.tools must be a list"}
		}
		for _, toolV := range tools {
			tool, ok := toolV.(*orderedObject)
			if !ok {
				return &IntegrationDescriptorError{Message: "Each requires.tools entry must be a mapping"}
			}
			toolName, _ := tool.Get("name")
			if s, ok := toolName.(string); !ok || strings.TrimSpace(s) == "" {
				return &IntegrationDescriptorError{Message: "requires.tools entry 'name' must be a non-empty string"}
			}
		}
	}

	providesV, _ := data.Get("provides")
	provides, ok := providesV.(*orderedObject)
	if !ok {
		return &IntegrationDescriptorError{Message: "'provides' must be a mapping"}
	}
	commandsV, hasCommands := provides.Get("commands")
	if !hasCommands {
		commandsV = []any{}
	}
	scriptsV, hasScripts := provides.Get("scripts")
	if !hasScripts {
		scriptsV = []any{}
	}
	commands, commandsIsList := commandsV.([]any)
	if hasCommands && !commandsIsList {
		return &IntegrationDescriptorError{Message: "Invalid provides.commands: expected a list"}
	}
	scripts, scriptsIsList := scriptsV.([]any)
	if hasScripts && !scriptsIsList {
		return &IntegrationDescriptorError{Message: "Invalid provides.scripts: expected a list"}
	}
	if !pyBool(commandsV) && !pyBool(scriptsV) {
		return &IntegrationDescriptorError{Message: "Integration must provide at least one command or script"}
	}
	for _, cmdV := range commands {
		cmd, ok := cmdV.(*orderedObject)
		if !ok {
			return &IntegrationDescriptorError{Message: "Each command entry must be a mapping"}
		}
		if !cmd.Has("name") || !cmd.Has("file") {
			return &IntegrationDescriptorError{Message: "Command entry missing 'name' or 'file'"}
		}
		cmdName, _ := cmd.Get("name")
		cmdFile, _ := cmd.Get("file")
		if s, ok := cmdName.(string); !ok || strings.TrimSpace(s) == "" {
			return &IntegrationDescriptorError{Message: "Command entry 'name' must be a non-empty string"}
		}
		fileStr, ok := cmdFile.(string)
		if !ok || strings.TrimSpace(fileStr) == "" {
			return &IntegrationDescriptorError{Message: "Command entry 'file' must be a non-empty string"}
		}
		if isUnsafeRelPath(fileStr) {
			return &IntegrationDescriptorError{Message: fmt.Sprintf(
				"Command entry 'file' must be a relative path without '..': %s", fileStr)}
		}
	}
	for _, scriptV := range scripts {
		s, ok := scriptV.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return &IntegrationDescriptorError{Message: "Script entry must be a non-empty string"}
		}
		if isUnsafeRelPath(s) {
			return &IntegrationDescriptorError{Message: fmt.Sprintf(
				"Script entry must be a relative path without '..': %s", s)}
		}
	}
	return nil
}

// isUnsafeRelPath mirrors: os.path.isabs(p) or ".." in Path(p).parts or
// Path(p).drive or Path(p).anchor. On POSIX, drive is always "" and anchor is
// "/" iff the path is absolute, so those reduce to the isabs check.
func isUnsafeRelPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

// integrationIDRE mirrors re.match(r"^[a-z0-9-]+$", id): a leading anchor plus a
// $ that (in Python's non-multiline mode) also matches immediately before a
// single trailing newline.
var integrationIDRE = regexp.MustCompile(`^[a-z0-9-]+\n?$`)

// ---------------------------------------------------------------------------
// Property accessors
// ---------------------------------------------------------------------------

func (d *IntegrationDescriptor) integration() *orderedObject {
	if v, ok := d.Data.Get("integration"); ok {
		if o, ok := v.(*orderedObject); ok {
			return o
		}
	}
	return newOrderedObject()
}

// ID returns integration.id.
func (d *IntegrationDescriptor) ID() string { return asString(getOr(d.integration(), "id")) }

// Name returns integration.name.
func (d *IntegrationDescriptor) Name() string { return asString(getOr(d.integration(), "name")) }

// Version returns integration.version.
func (d *IntegrationDescriptor) Version() string { return asString(getOr(d.integration(), "version")) }

// Description returns integration.description.
func (d *IntegrationDescriptor) Description() string {
	return asString(getOr(d.integration(), "description"))
}

// RequiresSpeckitVersion returns requires.speckit_version.
func (d *IntegrationDescriptor) RequiresSpeckitVersion() string {
	if v, ok := d.Data.Get("requires"); ok {
		if o, ok := v.(*orderedObject); ok {
			return asString(getOr(o, "speckit_version"))
		}
	}
	return ""
}

// Commands returns provides.commands (each entry as a plain map), or an empty
// slice.
func (d *IntegrationDescriptor) Commands() []map[string]any {
	return objListToMaps(d.providesGet("commands"))
}

// Scripts returns provides.scripts, or an empty slice.
func (d *IntegrationDescriptor) Scripts() []string {
	out := []string{}
	if arr, ok := d.providesGet("scripts").([]any); ok {
		for _, v := range arr {
			out = append(out, asString(v))
		}
	}
	return out
}

// Tools returns requires.tools (each entry as a plain map), or an empty slice
// (mirroring requires.get("tools") or []).
func (d *IntegrationDescriptor) Tools() []map[string]any {
	if v, ok := d.Data.Get("requires"); ok {
		if o, ok := v.(*orderedObject); ok {
			if tv, ok := o.Get("tools"); ok && pyBool(tv) {
				return objListToMaps(tv)
			}
		}
	}
	return []map[string]any{}
}

// GetHash returns the SHA-256 hash of the descriptor file, formatted as
// "sha256:<hex>".
func (d *IntegrationDescriptor) GetHash() (string, error) {
	data, err := os.ReadFile(d.Path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (d *IntegrationDescriptor) providesGet(key string) any {
	if v, ok := d.Data.Get("provides"); ok {
		if o, ok := v.(*orderedObject); ok {
			if pv, ok := o.Get(key); ok {
				return pv
			}
		}
	}
	return []any{}
}

func getOr(o *orderedObject, key string) any {
	v, _ := o.Get(key)
	return v
}

func objListToMaps(v any) []map[string]any {
	out := []map[string]any{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, e := range arr {
		switch t := e.(type) {
		case *orderedObject:
			out = append(out, orderedToMap(t))
		case map[string]any:
			out = append(out, t)
		default:
			out = append(out, map[string]any{})
		}
	}
	return out
}
