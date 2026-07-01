// Azure DevOps authentication provider.
//
// Faithful Go port of src/specify_cli/authentication/azure_devops.py.
package authentication

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// adoResourceID is the Azure DevOps resource ID for OAuth / Azure AD token
// acquisition.
const adoResourceID = "499b84ac-1321-427f-aa17-267ca6975798"

// AzureDevOpsAuth is the Azure DevOps authentication provider.
//
// It supports four auth schemes (ports azure_devops.AzureDevOpsAuth):
//
//   - "basic-pat" — PAT with empty username, Base64-encoded as ":<PAT>"
//   - "bearer" — pre-acquired OAuth / Azure AD token
//   - "azure-cli" — acquires a token via `az account get-access-token`
//   - "azure-ad" — acquires a token via OAuth2 client credentials flow
type AzureDevOpsAuth struct{}

// Key returns "azure-devops".
func (AzureDevOpsAuth) Key() string { return "azure-devops" }

// SupportedAuthSchemes returns ("basic-pat", "bearer", "azure-cli", "azure-ad").
func (AzureDevOpsAuth) SupportedAuthSchemes() []string {
	return []string{"basic-pat", "bearer", "azure-cli", "azure-ad"}
}

// AuthHeaders builds the Authorization header for the given scheme.
func (AzureDevOpsAuth) AuthHeaders(token, authScheme string) (map[string]string, error) {
	if authScheme == "basic-pat" {
		encoded := base64.StdEncoding.EncodeToString([]byte(":" + token))
		return map[string]string{"Authorization": "Basic " + encoded}, nil
	}
	if authScheme == "bearer" || authScheme == "azure-cli" || authScheme == "azure-ad" {
		return map[string]string{"Authorization": "Bearer " + token}, nil
	}
	return nil, fmt.Errorf("AzureDevOpsAuth does not support auth scheme %s", pyReprStr(authScheme))
}

// ResolveToken resolves the token, with special handling for azure-cli and
// azure-ad.
func (AzureDevOpsAuth) ResolveToken(entry AuthConfigEntry) string {
	if entry.Auth == "azure-cli" {
		return acquireViaAzCli()
	}
	if entry.Auth == "azure-ad" {
		return acquireViaClientCredentials(entry)
	}
	return defaultResolveToken(entry)
}

// acquireViaAzCli runs `az account get-access-token` and returns the access
// token, or "" (Python None) on any failure.
func acquireViaAzCli() string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "az",
		"account", "get-access-token",
		"--resource", adoResourceID,
		"--output", "json",
	)
	out, err := cmd.Output()
	if err != nil {
		// Nonzero exit, timeout, or spawn failure all map to None.
		return ""
	}
	var payload struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.AccessToken)
}

// acquireViaClientCredentials acquires a token via the OAuth2 client
// credentials flow, or "" (Python None) on any failure.
func acquireViaClientCredentials(entry AuthConfigEntry) string {
	if entry.TenantID == "" || entry.ClientID == "" || entry.ClientSecretEnv == "" {
		return ""
	}
	clientSecret := strings.TrimSpace(os.Getenv(entry.ClientSecretEnv))
	if clientSecret == "" {
		return ""
	}

	tokenURL := fmt.Sprintf(
		"https://login.microsoftonline.com/%s/oauth2/v2.0/token", entry.TenantID)
	body := "grant_type=" + url.QueryEscape("client_credentials") +
		"&client_id=" + url.QueryEscape(entry.ClientID) +
		"&client_secret=" + url.QueryEscape(clientSecret) +
		"&scope=" + url.QueryEscape(adoResourceID+"/.default")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		// urllib.request.urlopen raises HTTPError, caught and mapped to None.
		return ""
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return ""
	}
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.AccessToken)
}
