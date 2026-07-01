// GitHub authentication provider.
//
// Faithful Go port of src/specify_cli/authentication/github.py.
package authentication

import "fmt"

// GitHubAuth is the GitHub authentication provider.
//
// It supports the "bearer" auth scheme, used for PATs, fine-grained PATs, OAuth
// tokens, and GitHub App installation tokens. Ports github.GitHubAuth.
type GitHubAuth struct{}

// Key returns "github".
func (GitHubAuth) Key() string { return "github" }

// SupportedAuthSchemes returns ("bearer",).
func (GitHubAuth) SupportedAuthSchemes() []string { return []string{"bearer"} }

// AuthHeaders returns Authorization: Bearer <token>.
func (GitHubAuth) AuthHeaders(token, authScheme string) (map[string]string, error) {
	if authScheme != "bearer" {
		return nil, fmt.Errorf("GitHubAuth does not support auth scheme %s", pyReprStr(authScheme))
	}
	return map[string]string{"Authorization": "Bearer " + token}, nil
}

// ResolveToken resolves the token via the default provider behavior.
func (GitHubAuth) ResolveToken(entry AuthConfigEntry) string {
	return defaultResolveToken(entry)
}
