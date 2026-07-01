// Abstract base for authentication providers.
//
// Faithful Go port of src/specify_cli/authentication/base.py.
package authentication

import (
	"os"
	"strings"
)

// AuthProvider is the interface every authentication provider must implement.
//
// Ports the abstract base class base.AuthProvider. Implementations expose:
//
//   - Key() — unique provider identifier (e.g. "github", "azure-devops")
//   - SupportedAuthSchemes() — auth scheme strings this provider handles
//   - AuthHeaders(token, authScheme) — build headers from a resolved token
//   - ResolveToken(entry) — obtain the token for a config entry
type AuthProvider interface {
	// Key returns the unique provider identifier.
	Key() string

	// SupportedAuthSchemes returns the auth schemes this provider supports
	// (e.g. []string{"bearer"}), in declaration order.
	SupportedAuthSchemes() []string

	// AuthHeaders builds authentication headers for token using authScheme.
	// It returns a map with at least an "Authorization" key, or an error
	// (Python ValueError) for an unsupported scheme.
	AuthHeaders(token, authScheme string) (map[string]string, error)

	// ResolveToken resolves the token for entry, returning "" when no token is
	// available (Python None).
	ResolveToken(entry AuthConfigEntry) string
}

// defaultResolveToken is the default AuthProvider.resolve_token implementation:
// it reads from entry.Token directly, or from the environment variable named by
// entry.TokenEnv. It returns "" (Python None) when no non-empty token resolves.
//
// Ports base.AuthProvider.resolve_token.
func defaultResolveToken(entry AuthConfigEntry) string {
	if entry.Token != "" {
		if t := strings.TrimSpace(entry.Token); t != "" {
			return t
		}
		return ""
	}
	if entry.TokenEnv != "" {
		if val, ok := os.LookupEnv(entry.TokenEnv); ok {
			if val = strings.TrimSpace(val); val != "" {
				return val
			}
		}
	}
	return ""
}
