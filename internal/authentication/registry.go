// Package authentication provides the authentication provider registry and the
// config-driven, authenticated HTTP helpers used across the CLI.
//
// Credentials are opt-in only. No authentication headers are sent unless the
// user creates ~/.specify/auth.json mapping hosts to providers. Provider types
// define how to authenticate (Bearer, Basic-PAT, etc.) while the config file
// defines where and with what credentials.
//
// Faithful Go port of src/specify_cli/authentication/ (base.py, config.py,
// github.py, azure_devops.py, http.py, __init__.py). The exported OpenURL is the
// authenticated fetch that workflows/catalog.go, the integration/preset catalogs,
// and _github_http call via their injectable OpenURL/FetchURL hooks; the CLI's
// integrate stage wires those hooks to this package.
package authentication

import "fmt"

// authRegistry maps a provider key to its AuthProvider (Python AUTH_REGISTRY).
var authRegistry = map[string]AuthProvider{}

// registerProvider registers a provider in the global registry.
//
// It panics for an empty key (Python ValueError) or a duplicate key (Python
// KeyError); both only occur for built-ins at init, which are valid.
func registerProvider(p AuthProvider) {
	key := p.Key()
	if key == "" {
		panic("Cannot register provider with an empty key.")
	}
	if _, ok := authRegistry[key]; ok {
		panic(fmt.Sprintf("Provider with key %s is already registered.", pyReprStr(key)))
	}
	authRegistry[key] = p
}

// GetProvider returns the provider for key, or nil if not registered.
//
// Ports get_provider.
func GetProvider(key string) AuthProvider {
	if p, ok := authRegistry[key]; ok {
		return p
	}
	return nil
}

// init registers all built-in authentication providers (alphabetical), mirroring
// __init__._register_builtins.
func init() {
	registerProvider(AzureDevOpsAuth{})
	registerProvider(GitHubAuth{})
}
