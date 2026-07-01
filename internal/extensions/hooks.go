package extensions

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/initoptions"
	"github.com/sorins/go-speckit/internal/pyyaml"
	"gopkg.in/yaml.v3"
)

// HookExecutor manages extension hook execution. Ports the Python HookExecutor.
type HookExecutor struct {
	projectRoot      string
	extensionsDir    string
	configFile       string
	initOptionsCache map[string]any
}

// NewHookExecutor initializes a hook executor. Ports HookExecutor.__init__.
func NewHookExecutor(projectRoot string) *HookExecutor {
	return &HookExecutor{
		projectRoot:   projectRoot,
		extensionsDir: filepath.Join(projectRoot, ".specify", "extensions"),
		configFile:    filepath.Join(projectRoot, ".specify", "extensions.yml"),
	}
}

// loadInitOptions loads and caches persisted init options. Ports
// HookExecutor._load_init_options.
func (h *HookExecutor) loadInitOptions() map[string]any {
	if h.initOptionsCache == nil {
		payload := initoptions.LoadInitOptions(h.projectRoot)
		if payload == nil {
			payload = map[string]any{}
		}
		h.initOptionsCache = payload
	}
	return h.initOptionsCache
}

// skillNameFromCommand maps a command id like speckit.plan to speckit-plan.
// Ports HookExecutor._skill_name_from_command.
func skillNameFromCommand(command any) string {
	commandStr, ok := command.(string)
	if !ok {
		return ""
	}
	commandID := strings.TrimSpace(commandStr)
	if !strings.HasPrefix(commandID, "speckit.") {
		return ""
	}
	return "speckit-" + strings.ReplaceAll(commandID[len("speckit."):], ".", "-")
}

// renderHookInvocation renders an agent-specific invocation string for a hook
// command. Ports HookExecutor._render_hook_invocation.
func (h *HookExecutor) renderHookInvocation(command any) string {
	commandStr, ok := command.(string)
	if !ok {
		return ""
	}
	commandID := strings.TrimSpace(commandStr)
	if commandID == "" {
		return ""
	}

	initOptions := h.loadInitOptions()
	selectedAI, _ := initOptions["ai"].(string)
	aiSkillsEnabled := initoptions.IsAISkillsEnabled(initOptions)

	dollarSkillMode := agents.IsDollarSkillsAgent(selectedAI, aiSkillsEnabled)
	kimiSkillMode := selectedAI == "kimi"
	clineMode := selectedAI == "cline"

	skillName := skillNameFromCommand(commandID)
	if dollarSkillMode && skillName != "" {
		return "$" + skillName
	}
	if kimiSkillMode && skillName != "" {
		return "/skill:" + skillName
	}
	if clineMode {
		return "/" + formatClineCommandName(commandID)
	}

	useSlash := agents.IsSlashSkillsAgent(selectedAI, aiSkillsEnabled)
	if skillName != "" && useSlash {
		return "/" + skillName
	}
	return "/" + commandID
}

// formatClineCommandName mirrors cline.format_cline_command_name (idempotent).
func formatClineCommandName(cmdName string) string {
	cmdName = strings.ReplaceAll(cmdName, ".", "-")
	if !strings.HasPrefix(cmdName, "speckit-") {
		cmdName = "speckit-" + cmdName
	}
	return cmdName
}

func defaultHookConfig() map[string]any {
	return map[string]any{
		"installed": []any{},
		"settings":  map[string]any{"auto_execute_hooks": true},
		"hooks":     pyyaml.NewMap(),
	}
}

// configHooks returns config["hooks"] as an ordered event map. It returns an
// empty ordered map when the value is absent or of an unexpected type, so
// read-only callers never see a non-mapping (mirrors the Python normalization).
func configHooks(config map[string]any) *pyyaml.Map {
	if m, ok := config["hooks"].(*pyyaml.Map); ok && m != nil {
		return m
	}
	return pyyaml.NewMap()
}

// eventList returns the []any hook list stored under event in an ordered hook
// map, or nil when absent or not a list.
func eventList(hooks *pyyaml.Map, event string) []any {
	list, _ := hooks.GetOr(event, nil).([]any)
	return list
}

// GetProjectConfig loads and normalizes project-level extension configuration.
// Ports HookExecutor.get_project_config.
func (h *HookExecutor) GetProjectConfig() map[string]any {
	raw, err := os.ReadFile(h.configFile)
	if err != nil {
		return defaultHookConfig()
	}
	parsed := loadYAMLAny(raw)
	result, ok := asStringMap(parsed)
	if !ok {
		return defaultHookConfig()
	}
	// Normalize installed / settings.
	if _, ok := result["installed"].([]any); !ok {
		result["installed"] = []any{}
	}
	if _, ok := asStringMap(result["settings"]); !ok {
		result["settings"] = map[string]any{"auto_execute_hooks": true}
	} else {
		result["settings"], _ = asStringMap(result["settings"])
	}
	// Normalize hooks into an ordered event map preserving the file's event
	// declaration order (Python's dict is insertion-ordered).
	rawHooks, hooksOk := asStringMap(result["hooks"])
	if !hooksOk {
		result["hooks"] = pyyaml.NewMap()
		return result
	}
	ordered := pyyaml.NewMap()
	for _, eventKey := range mergedEventOrder(topMappingKeyOrder(raw, "hooks"), rawHooks) {
		list, isList := rawHooks[eventKey].([]any)
		if !isList {
			ordered.Set(eventKey, []any{})
			continue
		}
		filtered := []any{}
		for _, item := range list {
			if m, ok := asStringMap(item); ok {
				filtered = append(filtered, m)
			}
		}
		ordered.Set(eventKey, filtered)
	}
	result["hooks"] = ordered
	return result
}

// mergedEventOrder returns the declared event order followed by any event keys
// present in hooks but not covered by the declared order (sorted, for
// determinism).
func mergedEventOrder(declared []string, hooks map[string]any) []string {
	out := make([]string, 0, len(hooks))
	seen := map[string]bool{}
	for _, k := range declared {
		if _, ok := hooks[k]; ok && !seen[k] {
			out = append(out, k)
			seen[k] = true
		}
	}
	rest := make([]string, 0)
	for k := range hooks {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// SaveProjectConfig writes project-level extension configuration. Ports
// HookExecutor.save_project_config.
func (h *HookExecutor) SaveProjectConfig(config map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(h.configFile), 0o755); err != nil {
		return err
	}
	rendered, err := dumpExtensionsConfig(config)
	if err != nil {
		return err
	}
	return os.WriteFile(h.configFile, []byte(rendered), 0o644)
}

// RegisterExtension adds an extension to the installed list. Ports
// HookExecutor.register_extension.
func (h *HookExecutor) RegisterExtension(extensionID string) error {
	config := h.GetProjectConfig()
	rawInstalled := config["installed"]
	sanitized := sanitizeInstalledList(rawInstalled, extensionID, "")
	if !reflect.DeepEqual(sanitized, rawInstalled) {
		config["installed"] = sanitized
		return h.SaveProjectConfig(config)
	}
	return nil
}

// UnregisterExtension removes an extension from the installed list. Ports
// HookExecutor.unregister_extension.
func (h *HookExecutor) UnregisterExtension(extensionID string) error {
	config := h.GetProjectConfig()
	rawInstalled := config["installed"]
	sanitized := sanitizeInstalledList(rawInstalled, "", extensionID)
	if !reflect.DeepEqual(sanitized, rawInstalled) {
		config["installed"] = sanitized
		return h.SaveProjectConfig(config)
	}
	return nil
}

var installedIDPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// sanitizeInstalledList normalizes, deduplicates, and optionally adds/removes an
// extension id. Ports HookExecutor._sanitize_installed_list.
func sanitizeInstalledList(raw any, addID, removeID string) []any {
	installed, _ := raw.([]any)

	validID := func(s string) bool { return installedIDPattern.MatchString(strings.TrimSpace(s)) }
	validEntry := func(x any) bool {
		if s, ok := x.(string); ok {
			return validID(s)
		}
		if m, ok := asStringMap(x); ok {
			eid, ok := m["id"].(string)
			return ok && validID(eid)
		}
		return false
	}
	entryID := func(x any) string {
		if s, ok := x.(string); ok {
			return strings.TrimSpace(s)
		}
		m, _ := asStringMap(x)
		eid, _ := m["id"].(string)
		return strings.TrimSpace(eid)
	}
	isDict := func(x any) bool { _, ok := asStringMap(x); return ok }
	sortKey := func(x any) string {
		if s, ok := x.(string); ok {
			return s
		}
		m, _ := asStringMap(x)
		eid, _ := m["id"].(string)
		return eid
	}

	seen := map[string]any{}
	for _, x := range installed {
		if !validEntry(x) {
			continue
		}
		eid := entryID(x)
		if _, ok := seen[eid]; !ok || isDict(x) {
			seen[eid] = x
		}
	}
	if addID != "" && validID(addID) {
		if _, ok := seen[addID]; !ok {
			seen[addID] = addID
		}
	}
	if removeID != "" {
		delete(seen, removeID)
	}

	vals := make([]any, 0, len(seen))
	for _, v := range seen {
		vals = append(vals, v)
	}
	sort.SliceStable(vals, func(i, j int) bool { return sortKey(vals[i]) < sortKey(vals[j]) })
	return vals
}

// RegisterHooks registers extension hooks in project config. Ports
// HookExecutor.register_hooks.
func (h *HookExecutor) RegisterHooks(manifest *ExtensionManifest) error {
	if err := h.RegisterExtension(manifest.ID()); err != nil {
		return err
	}

	config := h.GetProjectConfig()
	changed := false

	// config["hooks"] is normalized to an ordered event map by GetProjectConfig.
	hooksAny := configHooks(config)
	if _, ok := config["hooks"].(*pyyaml.Map); !ok {
		config["hooks"] = hooksAny
		changed = true
	} else {
		// Sanitize existing hook lists to prevent crashes downstream.
		for _, hName := range hooksAny.Keys() {
			hVal, _ := hooksAny.Get(hName)
			list, isList := hVal.([]any)
			if !isList {
				hooksAny.Set(hName, []any{})
				changed = true
				continue
			}
			filtered := []any{}
			for _, item := range list {
				if _, ok := asStringMap(item); ok {
					filtered = append(filtered, item)
				}
			}
			if len(filtered) != len(list) {
				hooksAny.Set(hName, filtered)
				changed = true
			}
		}
	}

	manifestHooks := manifest.Hooks()
	declaredEvents := map[string]bool{}
	for k := range manifestHooks {
		declaredEvents[k] = true
	}

	// Purge this extension's entries from events the new manifest no longer
	// declares.
	for _, hName := range hooksAny.Keys() {
		if declaredEvents[hName] {
			continue
		}
		list := eventList(hooksAny, hName)
		kept := filterOutExtension(list, manifest.ID())
		if !reflect.DeepEqual(kept, list) {
			hooksAny.Set(hName, kept)
			changed = true
		}
	}

	// Register each hook, in manifest declaration order.
	for _, hookName := range manifest.HookOrder() {
		hookConfig := manifestHooks[hookName]
		if _, ok := hooksAny.GetOr(hookName, nil).([]any); !ok {
			hooksAny.Set(hookName, []any{})
			changed = true
		}

		newEntries := newOrderedEntries()
		for _, entryVal := range coerceHookEntries(hookConfig) {
			entry, ok := asStringMap(entryVal)
			if !ok {
				continue
			}
			command := entry["command"]
			if !pyBool(command) {
				continue
			}
			commandStr := pyStr(command)
			built := map[string]any{
				"extension":   manifest.ID(),
				"command":     command,
				"enabled":     true,
				"optional":    getOr(entry, "optional", true),
				"priority":    normalizePriority(getOr(entry, "priority", nil), DefaultHookPriority),
				"prompt":      getOr(entry, "prompt", fmt.Sprintf("Execute %s?", commandStr)),
				"description": getOr(entry, "description", ""),
				"condition":   getOr(entry, "condition", nil),
			}
			newEntries.set(commandStr, built)
		}

		originalList := eventList(hooksAny, hookName)
		deduped := filterOutExtension(originalList, manifest.ID())
		deduped = append(deduped, newEntries.values()...)
		if !reflect.DeepEqual(deduped, originalList) {
			hooksAny.Set(hookName, deduped)
			changed = true
		}
	}

	// Drop empty hook arrays, preserving event order.
	nonEmpty := pyyaml.NewMap()
	for _, name := range hooksAny.Keys() {
		v, _ := hooksAny.Get(name)
		if pyBool(v) {
			nonEmpty.Set(name, v)
		}
	}
	if nonEmpty.Len() != hooksAny.Len() {
		config["hooks"] = nonEmpty
		changed = true
	}

	if changed {
		return h.SaveProjectConfig(config)
	}
	return nil
}

// UnregisterHooks removes an extension's hooks from project config. Ports
// HookExecutor.unregister_hooks.
func (h *HookExecutor) UnregisterHooks(extensionID string) error {
	if err := h.UnregisterExtension(extensionID); err != nil {
		return err
	}

	config := h.GetProjectConfig()
	if _, ok := config["hooks"].(*pyyaml.Map); !ok {
		return nil
	}
	hooksAny := configHooks(config)

	for _, hookName := range hooksAny.Keys() {
		list, isList := hooksAny.GetOr(hookName, nil).([]any)
		if !isList {
			hooksAny.Set(hookName, []any{})
			continue
		}
		hooksAny.Set(hookName, filterOutExtension(list, extensionID))
	}

	nonEmpty := pyyaml.NewMap()
	for _, name := range hooksAny.Keys() {
		v, _ := hooksAny.Get(name)
		if pyBool(v) {
			nonEmpty.Set(name, v)
		}
	}
	config["hooks"] = nonEmpty

	return h.SaveProjectConfig(config)
}

// GetHooksForEvent returns enabled hooks for an event, sorted by priority. Ports
// HookExecutor.get_hooks_for_event.
func (h *HookExecutor) GetHooksForEvent(eventName string) []map[string]any {
	config := h.GetProjectConfig()
	hooksMap := configHooks(config)
	events := eventList(hooksMap, eventName)

	enabled := []map[string]any{}
	for _, item := range events {
		m, ok := asStringMap(item)
		if !ok {
			continue
		}
		if getBoolOr(m, "enabled", true) {
			enabled = append(enabled, m)
		}
	}
	sort.SliceStable(enabled, func(i, j int) bool {
		pi := normalizePriority(getOr(enabled[i], "priority", nil), DefaultHookPriority)
		pj := normalizePriority(getOr(enabled[j], "priority", nil), DefaultHookPriority)
		return pi < pj
	})
	return enabled
}

// ShouldExecuteHook reports whether a hook should execute given its condition.
// Ports HookExecutor.should_execute_hook.
func (h *HookExecutor) ShouldExecuteHook(hook map[string]any) bool {
	condition, _ := hook["condition"].(string)
	if !pyBool(hook["condition"]) {
		return true
	}
	extensionID, _ := hook["extension"].(string)
	return h.evaluateCondition(condition, extensionID)
}

var (
	condConfigIsSet = regexp.MustCompile(`(?i)^config\.([a-z0-9_.]+)\s+is\s+set`)
	condConfigCmp   = regexp.MustCompile(`(?i)^config\.([a-z0-9_.]+)\s*(==|!=)\s*["']([^"']+)["']`)
	condEnvIsSet    = regexp.MustCompile(`(?i)^env\.([a-z0-9_]+)\s+is\s+set`)
	condEnvCmp      = regexp.MustCompile(`(?i)^env\.([a-z0-9_]+)\s*(==|!=)\s*["']([^"']+)["']`)
)

// evaluateCondition evaluates a hook condition expression. Ports
// HookExecutor._evaluate_condition.
func (h *HookExecutor) evaluateCondition(condition, extensionID string) bool {
	condition = strings.TrimSpace(condition)

	if mtch := condConfigIsSet.FindStringSubmatch(condition); mtch != nil {
		keyPath := mtch[1]
		if extensionID == "" {
			return false
		}
		return NewConfigManager(h.projectRoot, extensionID).HasValue(keyPath)
	}

	if mtch := condConfigCmp.FindStringSubmatch(condition); mtch != nil {
		keyPath := mtch[1]
		operator := mtch[2]
		expected := mtch[3]
		if extensionID == "" {
			return false
		}
		actual := NewConfigManager(h.projectRoot, extensionID).GetValue(keyPath, nil)
		var normalized string
		if b, ok := actual.(bool); ok {
			if b {
				normalized = "true"
			} else {
				normalized = "false"
			}
		} else {
			normalized = pyStr(actual)
		}
		if operator == "==" {
			return normalized == expected
		}
		return normalized != expected
	}

	if mtch := condEnvIsSet.FindStringSubmatch(condition); mtch != nil {
		varName := strings.ToUpper(mtch[1])
		_, ok := os.LookupEnv(varName)
		return ok
	}

	if mtch := condEnvCmp.FindStringSubmatch(condition); mtch != nil {
		varName := strings.ToUpper(mtch[1])
		operator := mtch[2]
		expected := mtch[3]
		actual := os.Getenv(varName)
		if operator == "==" {
			return actual == expected
		}
		return actual != expected
	}

	return false
}

// FormatHookMessage formats a hook execution message for display. Ports
// HookExecutor.format_hook_message.
func (h *HookExecutor) FormatHookMessage(eventName string, hooks []map[string]any) string {
	if len(hooks) == 0 {
		return ""
	}

	lines := []string{"\n## Extension Hooks\n"}
	lines = append(lines, fmt.Sprintf("Hooks available for event '%s':\n", eventName))

	for _, hook := range hooks {
		extension := hook["extension"]
		command := hook["command"]
		invocation := h.renderHookInvocation(command)
		commandText := "<missing command>"
		if s, ok := command.(string); ok && strings.TrimSpace(s) != "" {
			commandText = s
		}
		displayInvocation := invocation
		if displayInvocation == "" {
			if commandText != "<missing command>" {
				displayInvocation = "/" + commandText
			} else {
				displayInvocation = "/<missing command>"
			}
		}
		optional := getBoolOr(hook, "optional", true)
		prompt := pyStrDefault(hook, "prompt", "")
		description := pyStrDefault(hook, "description", "")

		if optional {
			lines = append(lines, fmt.Sprintf("\n**Optional Hook**: %s", pyStr(extension)))
			lines = append(lines, fmt.Sprintf("Command: `%s`", displayInvocation))
			if description != "" {
				lines = append(lines, fmt.Sprintf("Description: %s", description))
			}
			lines = append(lines, fmt.Sprintf("\nPrompt: %s", prompt))
			lines = append(lines, fmt.Sprintf("To execute: `%s`", displayInvocation))
		} else {
			lines = append(lines, fmt.Sprintf("\n**Automatic Hook**: %s", pyStr(extension)))
			lines = append(lines, fmt.Sprintf("Executing: `%s`", displayInvocation))
			lines = append(lines, fmt.Sprintf("EXECUTE_COMMAND: %s", commandText))
			lines = append(lines, fmt.Sprintf("EXECUTE_COMMAND_INVOCATION: %s", displayInvocation))
		}
	}

	return strings.Join(lines, "\n")
}

// CheckHooksForEvent checks for hooks registered for an event. Ports
// HookExecutor.check_hooks_for_event.
func (h *HookExecutor) CheckHooksForEvent(eventName string) map[string]any {
	hooks := h.GetHooksForEvent(eventName)
	if len(hooks) == 0 {
		return map[string]any{"has_hooks": false, "hooks": []map[string]any{}, "message": ""}
	}

	executable := []map[string]any{}
	for _, hook := range hooks {
		if h.ShouldExecuteHook(hook) {
			executable = append(executable, hook)
		}
	}

	if len(executable) == 0 {
		return map[string]any{
			"has_hooks": false,
			"hooks":     []map[string]any{},
			"message":   fmt.Sprintf("# No executable hooks for event '%s' (conditions not met)", eventName),
		}
	}

	return map[string]any{
		"has_hooks": true,
		"hooks":     executable,
		"message":   h.FormatHookMessage(eventName, executable),
	}
}

// ExecuteHook returns execution information for a single hook. Ports
// HookExecutor.execute_hook.
func (h *HookExecutor) ExecuteHook(hook map[string]any) map[string]any {
	return map[string]any{
		"command":     hook["command"],
		"invocation":  h.renderHookInvocation(hook["command"]),
		"extension":   hook["extension"],
		"optional":    getOr(hook, "optional", true),
		"description": getOr(hook, "description", ""),
		"prompt":      getOr(hook, "prompt", ""),
	}
}

// EnableHooks enables all hooks for an extension. Ports HookExecutor.enable_hooks.
func (h *HookExecutor) EnableHooks(extensionID string) error {
	return h.setHooksEnabled(extensionID, true)
}

// DisableHooks disables all hooks for an extension. Ports
// HookExecutor.disable_hooks.
func (h *HookExecutor) DisableHooks(extensionID string) error {
	return h.setHooksEnabled(extensionID, false)
}

func (h *HookExecutor) setHooksEnabled(extensionID string, enabled bool) error {
	config := h.GetProjectConfig()
	if _, ok := config["hooks"].(*pyyaml.Map); !ok {
		return nil
	}
	hooksMap := configHooks(config)
	for _, hookName := range hooksMap.Keys() {
		list := eventList(hooksMap, hookName)
		for _, item := range list {
			if m, ok := asStringMap(item); ok {
				if s, _ := m["extension"].(string); s == extensionID {
					m["enabled"] = enabled
				}
			}
		}
	}
	return h.SaveProjectConfig(config)
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// filterOutExtension returns entries whose "extension" is not extensionID.
func filterOutExtension(list []any, extensionID string) []any {
	kept := []any{}
	for _, item := range list {
		m, ok := asStringMap(item)
		if ok {
			if s, _ := m["extension"].(string); s == extensionID {
				continue
			}
		}
		kept = append(kept, item)
	}
	return kept
}

func pyStrDefault(m map[string]any, key, def string) string {
	v, ok := m[key]
	if !ok {
		return def
	}
	return pyStr(v)
}

// orderedEntries is a command-keyed accumulator that preserves insertion order
// with move-to-end on duplicate keys, mirroring the Python dict used in
// register_hooks.
type orderedEntries struct {
	keys []string
	vals map[string]map[string]any
}

func newOrderedEntries() *orderedEntries {
	return &orderedEntries{vals: map[string]map[string]any{}}
}

func (o *orderedEntries) set(key string, val map[string]any) {
	if _, ok := o.vals[key]; ok {
		for i, k := range o.keys {
			if k == key {
				o.keys = append(o.keys[:i], o.keys[i+1:]...)
				break
			}
		}
	}
	o.keys = append(o.keys, key)
	o.vals[key] = val
}

func (o *orderedEntries) values() []any {
	out := make([]any, 0, len(o.keys))
	for _, k := range o.keys {
		out = append(out, o.vals[k])
	}
	return out
}

// loadYAMLAny parses YAML bytes into a normalized Go value; returns nil on error.
func loadYAMLAny(raw []byte) any {
	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	return normalizeYAML(parsed)
}
