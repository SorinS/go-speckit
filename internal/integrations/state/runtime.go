// This file ports src/specify_cli/integration_runtime.py: runtime helpers for
// integration commands. It resolves the raw/parsed CLI options and the
// invocation separator for an integration operation, drawing on either
// caller-supplied values or the settings stored in integration state.
//
// The Python module accepts the integration as an untyped "Any"; here it is the
// concrete integrations.Integration interface (this subpackage may import
// internal/integrations, never the reverse, so there is no import cycle).
// Optional "str | None" values are *string (nil == None); "dict | None" runtime
// options are map[string]any (nil == None).
package intstate

import "github.com/sorins/go-speckit/internal/integrations"

// ParseOptions ports the ParseOptions callable type: it parses a raw options
// string into a parsed-options map, returning nil (== None) when there is
// nothing to parse.
type ParseOptions func(integration integrations.Integration, rawOptions string) map[string]any

// ResolveIntegrationOptions ports resolve_integration_options: resolve raw and
// parsed options for an integration operation. rawOptions is nil == None.
// Returns (raw, parsed) where either may be nil == None.
func ResolveIntegrationOptions(
	integration integrations.Integration,
	state map[string]any,
	key string,
	rawOptions *string,
	parseOptions ParseOptions,
) (*string, map[string]any) {
	if rawOptions != nil {
		return rawOptions, parseOptions(integration, *rawOptions)
	}

	setting := IntegrationSetting(state, key)

	var storedRaw *string
	if s, ok := setting["raw_options"].(string); ok {
		storedRaw = &s
	}

	if storedParsed, ok := toStringKeyedMap(setting["parsed_options"]); ok {
		// `stored_parsed or None`: an empty dict resolves to None.
		if len(storedParsed) == 0 {
			return storedRaw, nil
		}
		return storedRaw, storedParsed
	}

	if storedRaw != nil && *storedRaw != "" {
		return storedRaw, parseOptions(integration, *storedRaw)
	}

	return nil, nil
}

// WithIntegrationSetting ports with_integration_setting: return integration
// settings with key updated. scriptType and rawOptions are nil == None; a nil
// parsedOptions means None while a non-nil (even empty) map means "provided".
func WithIntegrationSetting(
	state map[string]any,
	key string,
	integration integrations.Integration,
	scriptType *string,
	rawOptions *string,
	parsedOptions map[string]any,
) map[string]map[string]any {
	settings := IntegrationSettings(state)

	current := map[string]any{}
	for k, v := range settings[key] {
		current[k] = v
	}

	if scriptType != nil && *scriptType != "" {
		current["script"] = *scriptType
	}
	if rawOptions != nil {
		current["raw_options"] = *rawOptions
	} else if v, ok := current["raw_options"]; ok && !pyTruthy(v) {
		delete(current, "raw_options")
	}

	if parsedOptions != nil {
		current["parsed_options"] = parsedOptions
	} else if rawOptions != nil {
		delete(current, "parsed_options")
	}

	current["invoke_separator"] = integration.EffectiveInvokeSeparator(parsedOptions)
	settings[key] = current
	return settings
}

// InvokeSeparatorForIntegration ports invoke_separator_for_integration: resolve
// the invocation separator for stored/default integration state. A nil
// parsedOptions means None; a non-nil map is used directly.
func InvokeSeparatorForIntegration(
	integration integrations.Integration,
	state map[string]any,
	key string,
	parsedOptions map[string]any,
) string {
	if parsedOptions != nil {
		return integration.EffectiveInvokeSeparator(parsedOptions)
	}

	setting := IntegrationSetting(state, key)

	if storedSeparator, ok := setting["invoke_separator"].(string); ok && storedSeparator != "" {
		return storedSeparator
	}

	if storedParsed, ok := toStringKeyedMap(setting["parsed_options"]); ok {
		return integration.EffectiveInvokeSeparator(storedParsed)
	}

	return integration.EffectiveInvokeSeparator(nil)
}
