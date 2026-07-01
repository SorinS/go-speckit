// Authentication configuration loader.
//
// Reads ~/.specify/auth.json to determine which hosts receive credentials and
// which provider/auth-scheme to use. No credentials are sent without an explicit
// opt-in via this file.
//
// Faithful Go port of src/specify_cli/authentication/config.py.
package authentication

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// AuthConfigEntry is a single provider entry from auth.json.
//
// Ports the frozen dataclass config.AuthConfigEntry. The optional string fields
// (Token, TokenEnv, TenantID, ClientID, ClientSecretEnv) use "" to represent
// Python's None; a present token is always validated to be non-empty.
type AuthConfigEntry struct {
	Hosts    []string
	Provider string
	Auth     string
	Token    string
	TokenEnv string
	// Azure AD service-principal fields
	TenantID        string
	ClientID        string
	ClientSecretEnv string
}

// defaultConfigPath returns ~/.specify/auth.json (config._default_config_path).
func defaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return filepath.Join(home, ".specify", "auth.json")
}

// isValidHostPattern returns true for safe host patterns: exact hostnames or
// "*.suffix" only. Rejects patterns like "*github.com" (which would match
// "github.com.evil.com") or multi-wildcard forms.
//
// Ports config._is_valid_host_pattern.
func isValidHostPattern(pattern string) bool {
	if !strings.Contains(pattern, "*") {
		return true // exact hostname — already validated as non-empty
	}
	// Only *.suffix is allowed; no other wildcard positions
	return strings.HasPrefix(pattern, "*.") && !strings.Contains(pattern[2:], "*")
}

// LoadAuthConfig loads and validates auth.json, returning configured entries.
//
// An empty path selects ~/.specify/auth.json. Returns a nil slice when the file
// does not exist — this means all HTTP requests will be unauthenticated (opt-in
// model). Returns an error (Python ValueError) on schema violations.
//
// Ports config.load_auth_config.
func LoadAuthConfig(path string) ([]AuthConfigEntry, error) {
	configPath := path
	if configPath == "" {
		configPath = defaultConfigPath()
	}

	fi, err := os.Stat(configPath)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, nil
	}

	// Warn (but don't fail) if the file is world/group-readable (POSIX only).
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm()&0o044 != 0 {
			warn(fmt.Sprintf(
				"%s is readable by group/others. Consider restricting with: chmod 600 %s",
				configPath, configPath))
		}
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}

	raw, err := jsonLoads(data)
	if err != nil {
		return nil, err
	}

	rawObj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("auth.json must be a JSON object, got %s", pyJSONTypeName(raw))
	}

	providersRaw, ok := rawObj["providers"].([]any)
	if !ok {
		return nil, errors.New("auth.json must contain a 'providers' array")
	}

	var entries []AuthConfigEntry
	for i, entryAny := range providersRaw {
		entryRaw, ok := entryAny.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("providers[%d]: must be a JSON object", i)
		}

		hostsArr, ok := entryRaw["hosts"].([]any)
		if !ok || len(hostsArr) == 0 {
			return nil, fmt.Errorf("providers[%d]: 'hosts' must be a non-empty array", i)
		}
		for _, hv := range hostsArr {
			s, ok := hv.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("providers[%d]: each host must be a non-empty string", i)
			}
		}
		// Normalize hosts: strip whitespace and lowercase
		hosts := make([]string, 0, len(hostsArr))
		for _, hv := range hostsArr {
			hosts = append(hosts, strings.ToLower(strings.TrimSpace(hv.(string))))
		}
		// Reject dangerous wildcard forms (e.g. *github.com matches github.com.evil.com)
		for _, h := range hosts {
			if !isValidHostPattern(h) {
				return nil, fmt.Errorf(
					"providers[%d]: invalid host pattern %s. Only exact hostnames or "+
						"'*.suffix' forms are allowed (e.g. 'github.com' or '*.visualstudio.com').",
					i, pyReprStr(h))
			}
		}

		provider, _ := entryRaw["provider"].(string)
		if provider == "" {
			return nil, fmt.Errorf("providers[%d]: 'provider' must be a non-empty string", i)
		}

		auth, _ := entryRaw["auth"].(string)
		if auth == "" {
			return nil, fmt.Errorf("providers[%d]: 'auth' must be a non-empty string", i)
		}

		tokenVal := entryRaw["token"]
		tokenEnvVal := entryRaw["token_env"]

		// Validate token/token_env types
		if tokenVal != nil {
			s, ok := tokenVal.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("providers[%d]: 'token' must be a non-empty string", i)
			}
		}
		if tokenEnvVal != nil {
			s, ok := tokenEnvVal.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("providers[%d]: 'token_env' must be a non-empty string", i)
			}
		}

		// Validate provider+scheme compatibility
		prov := GetProvider(provider)
		if prov == nil {
			return nil, fmt.Errorf(
				"providers[%d]: unknown provider %s; registered: %s",
				i, pyReprStr(provider), pyReprStrList(registeredKeysSorted()))
		}
		if !containsStr(prov.SupportedAuthSchemes(), auth) {
			return nil, fmt.Errorf(
				"providers[%d]: provider %s does not support auth scheme %s; supported: %s",
				i, pyReprStr(provider), pyReprStr(auth), pyReprStrList(prov.SupportedAuthSchemes()))
		}

		// Validate token source based on auth scheme
		switch auth {
		case "bearer", "basic-pat":
			if !pyTruthy(tokenVal) && !pyTruthy(tokenEnvVal) {
				return nil, fmt.Errorf(
					"providers[%d]: auth=%s requires 'token' or 'token_env'", i, pyReprStr(auth))
			}
		case "azure-ad":
			tid := entryRaw["tenant_id"]
			cid := entryRaw["client_id"]
			cse := entryRaw["client_secret_env"]
			if !pyTruthy(tid) || !pyTruthy(cid) || !pyTruthy(cse) {
				return nil, fmt.Errorf(
					"providers[%d]: auth='azure-ad' requires 'tenant_id', 'client_id', "+
						"and 'client_secret_env'", i)
			}
			for _, f := range []struct {
				name string
				val  any
			}{{"tenant_id", tid}, {"client_id", cid}, {"client_secret_env", cse}} {
				s, ok := f.val.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return nil, fmt.Errorf(
						"providers[%d]: '%s' must be a non-empty string", i, f.name)
				}
			}
		}
		// azure-cli needs no extra fields

		entries = append(entries, AuthConfigEntry{
			Hosts:           hosts,
			Provider:        provider,
			Auth:            auth,
			Token:           asStringOrEmpty(tokenVal),
			TokenEnv:        asStringOrEmpty(tokenEnvVal),
			TenantID:        asStringOrEmpty(entryRaw["tenant_id"]),
			ClientID:        asStringOrEmpty(entryRaw["client_id"]),
			ClientSecretEnv: asStringOrEmpty(entryRaw["client_secret_env"]),
		})
	}

	return entries, nil
}

// findEntriesForURL returns entries whose Hosts match the hostname of url.
//
// Ports config.find_entries_for_url.
func findEntriesForURL(rawurl string, entries []AuthConfigEntry) []AuthConfigEntry {
	hostname := strings.ToLower(urlHostname(rawurl))
	if hostname == "" {
		return nil
	}
	var out []AuthConfigEntry
	for _, e := range entries {
		for _, pattern := range e.Hosts {
			if pattern == hostname || fnmatch(hostname, pattern) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// jsonLoads parses JSON the way json.loads does, preserving the int/float
// distinction (via json.Number) needed for Python-faithful type-name errors and
// rejecting trailing data.
func jsonLoads(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("Extra data")
	}
	return v, nil
}

// pyJSONTypeName mirrors Python type(v).__name__ for a json.loads result.
func pyJSONTypeName(v any) string {
	switch t := v.(type) {
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	case string:
		return "str"
	case bool:
		return "bool"
	case nil:
		return "NoneType"
	case json.Number:
		if strings.ContainsAny(string(t), ".eE") {
			return "float"
		}
		return "int"
	default:
		return "object"
	}
}

// pyTruthy mirrors Python bool(v) for a json.loads result.
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, _ := t.Float64()
		return f != 0
	case []any:
		return len(t) != 0
	case map[string]any:
		return len(t) != 0
	default:
		return true
	}
}

func asStringOrEmpty(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func containsStr(items []string, want string) bool {
	for _, s := range items {
		if s == want {
			return true
		}
	}
	return false
}

// pyReprStr mirrors Python repr(s) for the simple strings this package prints
// (host patterns, provider keys, auth schemes): single quotes unless the string
// contains a single quote and no double quote.
func pyReprStr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// pyReprStrList mirrors Python repr(list_of_strings): [ 'a', 'b' ].
func pyReprStrList(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = pyReprStr(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// registeredKeysSorted returns sorted(AUTH_REGISTRY.keys()).
func registeredKeysSorted() []string {
	keys := make([]string, 0, len(authRegistry))
	for k := range authRegistry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
