// Package githubhttp provides shared GitHub HTTP request helpers.
//
// It ports src/specify_cli/_github_http.py.
//
// It provides BuildGithubRequest() for attaching GITHUB_TOKEN / GH_TOKEN
// credentials to requests targeting GitHub-hosted domains, and
// ResolveGithubReleaseAssetAPIURL() — used by extensions, presets, and
// workflow URL resolution — to translate browser release-download URLs into
// GitHub REST API asset URLs. Authenticated downloads themselves go through
// the config-driven helpers in the authentication HTTP package.
package githubhttp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
)

// GitHubHosts is the set of GitHub-owned hostnames that should receive the
// Authorization header. It includes codeload.github.com because GitHub archive
// URL downloads (e.g. /archive/refs/tags/<tag>.zip) redirect there and require
// auth for private repositories.
//
// Ports the GITHUB_HOSTS frozenset.
var GitHubHosts = map[string]struct{}{
	"raw.githubusercontent.com": {},
	"github.com":                {},
	"api.github.com":            {},
	"codeload.github.com":       {},
}

// OpenURLFunc is a callable compatible with the authentication package's
// open_url helper, used for authenticated release-metadata lookups. It returns
// a readable, closable body for the given URL with a per-request timeout in
// seconds.
type OpenURLFunc func(url string, timeout int) (io.ReadCloser, error)

// BuildGithubRequest builds an *http.Request, adding a GitHub auth header when
// available.
//
// It reads GITHUB_TOKEN or GH_TOKEN from the environment and attaches an
// "Authorization: Bearer <value>" header when the target hostname is one of the
// known GitHub-owned domains. Non-GitHub URLs are returned as plain requests so
// credentials are never leaked to third-party hosts.
//
// It returns an error (ports ValueError) if url is empty or whitespace-only, if
// url does not use the http or https scheme, or if url does not include a
// hostname.
func BuildGithubRequest(rawURL string) (*http.Request, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fmt.Errorf("url must not be empty")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("url must start with http:// or https://, got: '%s'", rawURL)
	}
	if parsed.Hostname() == "" {
		return nil, fmt.Errorf("url must include a hostname, got: '%s'", rawURL)
	}

	githubToken := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	ghToken := strings.TrimSpace(os.Getenv("GH_TOKEN"))
	token := githubToken
	if token == "" {
		token = ghToken
	}

	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	hostname := strings.ToLower(parsed.Hostname())
	if token != "" {
		if _, ok := GitHubHosts[hostname]; ok {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return req, nil
}

// hostMatches reports whether hostname matches a pattern (exact or "*.suffix").
//
// Ports _host_matches.
func hostMatches(hostname string, patterns []string) bool {
	hostname = strings.ToLower(hostname)
	for _, p := range patterns {
		if p == hostname {
			return true
		}
		if ok, err := path.Match(p, hostname); err == nil && ok {
			return true
		}
	}
	return false
}

// isAssetPath reports whether segments describe a REST API release-asset path:
// repos/<owner>/<repo>/releases/assets/<id...>.
func isAssetPath(segments []string) bool {
	return len(segments) >= 6 &&
		segments[0] == "repos" &&
		segments[3] == "releases" &&
		segments[4] == "assets"
}

// releaseData mirrors the subset of the GitHub release JSON we consume.
type releaseData struct {
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"assets"`
}

// ResolveGithubReleaseAssetAPIURL resolves a GitHub release browser-download URL
// to its REST API asset URL.
//
// It works for public github.com and for GitHub Enterprise Server (GHES) hosts.
// A host is treated as GHES when it matches one of githubHosts (exact hostname
// or "*.suffix") — supply the hosts the user has trusted under a "github"
// provider in auth.json. This allowlist is the security gate: unlisted hosts
// never receive GHES API treatment, so a malicious catalog cannot induce an API
// request to an arbitrary host.
//
// For a public URL the API base is https://api.github.com; for a GHES host it
// is {scheme}://{host[:port]}/api/v3. It returns the API asset URL (with ok
// true), the input unchanged if it is already an API asset URL, or ok false
// when the URL is not a resolvable GitHub release download or the lookup fails.
//
// timeout is the per-request timeout in seconds; githubHosts holds the host
// patterns to treat as GitHub Enterprise Server.
//
// Ports resolve_github_release_asset_api_url.
func ResolveGithubReleaseAssetAPIURL(downloadURL string, openURL OpenURLFunc, timeout int, githubHosts []string) (string, bool) {
	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return "", false
	}
	hostname := strings.ToLower(parsed.Hostname())

	// Python uses the raw (still percent-encoded) path and unquotes each
	// segment; Go's url.Path is already decoded, so use EscapedPath().
	rawSegments := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
	parts := make([]string, len(rawSegments))
	for i, seg := range rawSegments {
		if decoded, derr := url.PathUnescape(seg); derr == nil {
			parts[i] = decoded
		} else {
			parts[i] = seg
		}
	}

	isGHES := hostname != ""
	if isGHES {
		if _, ok := GitHubHosts[hostname]; ok {
			isGHES = false
		}
	}
	if isGHES {
		isGHES = hostMatches(hostname, githubHosts)
	}

	// Already a REST API asset URL — use it directly. Pure passthrough induces
	// no new request, so it is gated on path shape alone rather than the GHES
	// allowlist.
	if hostname == "api.github.com" && isAssetPath(parts) {
		return downloadURL, true
	}
	if hostname != "" && len(parts) >= 2 && parts[0] == "api" && parts[1] == "v3" && isAssetPath(parts[2:]) {
		return downloadURL, true
	}

	// Determine the REST API base for browser release-download URLs.
	var apiBase string
	switch {
	case hostname == "github.com":
		apiBase = "https://api.github.com"
	case isGHES:
		authority := hostname
		if port := parsed.Port(); port != "" {
			authority = hostname + ":" + port
		}
		apiBase = parsed.Scheme + "://" + authority + "/api/v3"
	default:
		return "", false
	}

	// Expecting /<owner>/<repo>/releases/download/<tag>/<asset>
	if len(parts) < 6 || parts[2] != "releases" || parts[3] != "download" {
		return "", false
	}

	owner, repo, tag := parts[0], parts[1], parts[4]
	assetName := strings.Join(parts[5:], "/")
	encodedTag := quoteAll(tag)
	releaseURL := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s", apiBase, owner, repo, encodedTag)

	body, err := openURL(releaseURL, timeout)
	if err != nil {
		return "", false
	}
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", false
	}
	var data releaseData
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", false
	}

	for _, asset := range data.Assets {
		if asset.Name == assetName && asset.URL != "" {
			return asset.URL, true
		}
	}
	return "", false
}

// quoteAll percent-encodes a string the way Python's urllib.parse.quote does
// with safe="": every byte except the unreserved set (ALPHA / DIGIT / "_.-~")
// is escaped, operating over the UTF-8 bytes.
func quoteAll(s string) string {
	const upperhex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperhex[c>>4])
			b.WriteByte(upperhex[c&0x0F])
		}
	}
	return b.String()
}

func isUnreserved(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	case c == '_' || c == '.' || c == '-' || c == '~':
		return true
	default:
		return false
	}
}
