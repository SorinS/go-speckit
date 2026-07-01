// Authenticated HTTP helpers driven by ~/.specify/auth.json.
//
// No credentials are sent unless the user has created auth.json. For each
// outbound URL the helper matches the hostname against configured entries,
// resolves the token via the appropriate provider, and attaches auth headers.
// Redirect safety is enforced: the Authorization header is stripped when a
// redirect leaves the entry's declared hosts (or downgrades HTTPS). On 401/403
// the next matching entry is tried, then unauthenticated.
//
// Faithful Go port of src/specify_cli/authentication/http.py.
package authentication

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Per-process config cache (ports the module-level cache/override in http.py)
// ---------------------------------------------------------------------------

var (
	configMu          sync.Mutex
	configOverride    []AuthConfigEntry
	configOverrideSet bool
	configCache       []AuthConfigEntry
	configCacheLoaded bool
)

// SetConfigOverride installs an in-memory auth config, bypassing auth.json. It
// mirrors http._config_override and exists for testing; an empty (non-nil) slice
// is a valid override that disables all authentication.
func SetConfigOverride(entries []AuthConfigEntry) {
	configMu.Lock()
	defer configMu.Unlock()
	configOverride = entries
	configOverrideSet = true
}

// ClearConfigOverride removes any override installed by SetConfigOverride.
func ClearConfigOverride() {
	configMu.Lock()
	defer configMu.Unlock()
	configOverride = nil
	configOverrideSet = false
}

// ResetConfigCache clears the cached auth.json load so the next request re-reads
// it. Mirrors resetting http._config_cache to None.
func ResetConfigCache() {
	configMu.Lock()
	defer configMu.Unlock()
	configCache = nil
	configCacheLoaded = false
}

// loadConfig loads the auth config, using the override if set. The result is
// cached per-process so auth.json is read at most once and any warning about a
// malformed file fires only once. Ports http._load_config.
func loadConfig() []AuthConfigEntry {
	configMu.Lock()
	defer configMu.Unlock()
	if configOverrideSet {
		return configOverride
	}
	if configCacheLoaded {
		return configCache
	}
	entries, err := LoadAuthConfig("")
	if err != nil {
		warn(fmt.Sprintf(
			"Failed to load %s: %s. All requests will be unauthenticated.",
			defaultConfigPath(), err))
		entries = nil
	}
	configCache = entries
	configCacheLoaded = true
	return configCache
}

// warn emits a non-fatal warning to stderr, mirroring Python's warnings.warn.
func warn(msg string) {
	fmt.Fprintln(os.Stderr, msg)
}

// ---------------------------------------------------------------------------
// Response / errors
// ---------------------------------------------------------------------------

// Response is the value returned by OpenURL for a successful request. It exposes
// the response body (Read/Close) plus GetURL for the post-redirect final URL,
// mirroring the parts of urllib's response object the callers use (resp.read(),
// resp.close(), resp.geturl()). It satisfies both io.ReadCloser and the
// workflows.CatalogResponse interface.
type Response struct {
	body     io.ReadCloser
	finalURL string
}

// Read reads from the response body.
func (r *Response) Read(p []byte) (int, error) { return r.body.Read(p) }

// Close closes the response body.
func (r *Response) Close() error { return r.body.Close() }

// GetURL returns the final URL after any redirects (Python resp.geturl()).
func (r *Response) GetURL() string { return r.finalURL }

// HTTPError mirrors urllib.error.HTTPError: it carries the status Code and is
// returned by OpenURL for a non-2xx response (except 401/403 during an
// authenticated attempt, which fall through to the next entry).
type HTTPError struct {
	Code   int
	Reason string
	URL    string
}

// Error formats the error like str(urllib.error.HTTPError): "HTTP Error 404: Not Found".
func (e *HTTPError) Error() string {
	return fmt.Sprintf("HTTP Error %d: %s", e.Code, e.Reason)
}

// RedirectValidator is called with (oldURL, newURL) before following each
// redirect; returning an error rejects the redirect (Python's validator raising).
type RedirectValidator func(oldURL, newURL string) error

// ---------------------------------------------------------------------------
// Request building
// ---------------------------------------------------------------------------

// BuildRequest builds an *http.Request, attaching auth when config matches.
//
// It uses the first matching entry from auth.json whose token resolves and
// returns a plain request when no entry matches or the file doesn't exist. Any
// Authorization key in extraHeaders is stripped to prevent bypass. Ports
// http.build_request.
func BuildRequest(rawurl string, extraHeaders map[string]string) (*http.Request, error) {
	headers := mergeHeaders(extraHeaders, nil)
	for _, entry := range findEntriesForURL(rawurl, loadConfig()) {
		provider := GetProvider(entry.Provider)
		if provider == nil {
			continue
		}
		token := provider.ResolveToken(entry)
		if token != "" {
			authHeaders, err := provider.AuthHeaders(token, entry.Auth)
			if err != nil {
				return nil, err
			}
			for k, v := range authHeaders {
				headers[k] = v
			}
			break
		}
	}
	req, err := http.NewRequest(http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

// GithubProviderHosts returns host patterns from every "github" provider entry
// in auth.json. Used to classify which hosts are GitHub Enterprise Server
// instances when resolving release-asset download URLs. Ports
// http.github_provider_hosts.
func GithubProviderHosts() []string {
	var hosts []string
	for _, entry := range loadConfig() {
		if entry.Provider == "github" {
			hosts = append(hosts, entry.Hosts...)
		}
	}
	return hosts
}

// mergeHeaders builds a header map from extraHeaders (with any Authorization key
// stripped to prevent bypass), then overlays authHeaders so auth cannot be
// overridden by extraHeaders.
func mergeHeaders(extraHeaders, authHeaders map[string]string) map[string]string {
	merged := map[string]string{}
	for k, v := range extraHeaders {
		if strings.ToLower(k) != "authorization" {
			merged[k] = v
		}
	}
	for k, v := range authHeaders {
		merged[k] = v
	}
	return merged
}

// ---------------------------------------------------------------------------
// open_url
// ---------------------------------------------------------------------------

// OpenURL opens url with config-driven auth, redirect stripping, and fallthrough.
//
//  1. Find auth.json entries whose hosts match the URL.
//  2. For each entry, resolve the token and try the request.
//  3. On 401/403 move to the next matching entry.
//  4. After all entries are exhausted (or none matched), try unauthenticated.
//  5. Non-auth errors (404, 500, network) return immediately.
//
// extraHeaders (e.g. Accept) are merged into every attempt; any Authorization
// key is stripped. redirectValidator, when non-nil, is called with (oldURL,
// newURL) before following each redirect and may return an error to reject it.
//
// Ports http.open_url. The returned *Response is only produced for a 2xx (or
// followed-to-2xx) response.
func OpenURL(rawurl string, timeout int, extraHeaders map[string]string, redirectValidator RedirectValidator) (*Response, error) {
	entries := findEntriesForURL(rawurl, loadConfig())

	// Try each matching entry.
	for _, entry := range entries {
		provider := GetProvider(entry.Provider)
		if provider == nil {
			continue
		}
		token := provider.ResolveToken(entry)
		if token == "" {
			continue
		}
		authHeaders, err := provider.AuthHeaders(token, entry.Auth)
		if err != nil {
			return nil, err
		}
		headers := mergeHeaders(extraHeaders, authHeaders)
		resp, err := doRequest(rawurl, timeout, headers, entry.Hosts, redirectValidator)
		if err != nil {
			if he, ok := err.(*HTTPError); ok && (he.Code == 401 || he.Code == 403) {
				continue // try next entry
			}
			return nil, err
		}
		return resp, nil
	}

	// No entry worked (or none matched) — unauthenticated fallback.
	headers := mergeHeaders(extraHeaders, nil)
	return doRequest(rawurl, timeout, headers, nil, redirectValidator)
}

// doRequest performs a single GET, following redirects while managing the
// Authorization header per hosts/downgrade rules and running redirectValidator.
// It returns a *Response for a <400 status and an *HTTPError for >=400.
func doRequest(rawurl string, timeout int, headers map[string]string, hosts []string, redirectValidator RedirectValidator) (*Response, error) {
	req, err := http.NewRequest(http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{
		Transport:     newTransport(timeout),
		CheckRedirect: newCheckRedirect(hosts, redirectValidator),
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}

	finalURL := rawurl
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	if resp.StatusCode >= 400 {
		reason := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
		resp.Body.Close()
		return nil, &HTTPError{Code: resp.StatusCode, Reason: reason, URL: finalURL}
	}
	return &Response{body: resp.Body, finalURL: finalURL}, nil
}

// newTransport builds a transport whose timeouts mirror urllib's per-operation
// socket timeout (connect, TLS handshake, and response headers), rather than a
// single total deadline that would prematurely abort a large but steady download.
func newTransport(timeout int) *http.Transport {
	d := time.Duration(timeout) * time.Second
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: d, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   d,
		ResponseHeaderTimeout: d,
		ExpectContinueTimeout: time.Second,
	}
}

// newCheckRedirect returns a CheckRedirect that ports _StripAuthOnRedirect: it
// runs the validator, then carries the Authorization header forward only when the
// new host is in hosts and the request is not an HTTPS downgrade, reading the
// header off the previous hop so that once stripped it stays stripped.
func newCheckRedirect(hosts []string, redirectValidator RedirectValidator) func(*http.Request, []*http.Request) error {
	return func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		prev := via[len(via)-1]
		if redirectValidator != nil {
			if err := redirectValidator(prev.URL.String(), r.URL.String()); err != nil {
				return err
			}
		}
		// Python reads Authorization off the request that received the redirect,
		// so a header dropped at an earlier hop is not resurrected here.
		originalAuth := prev.Header.Get("Authorization")
		hostname := strings.ToLower(r.URL.Hostname())
		isHTTPSDowngrade := prev.URL.Scheme == "https" && r.URL.Scheme != "https"
		if hostnameInHosts(hostname, hosts) && !isHTTPSDowngrade {
			if originalAuth != "" {
				r.Header.Set("Authorization", originalAuth)
			}
		} else {
			r.Header.Del("Authorization")
		}
		return nil
	}
}

// ---------------------------------------------------------------------------
// Host matching
// ---------------------------------------------------------------------------

// hostnameInHosts reports whether hostname matches any pattern in hosts. Ports
// http._hostname_in_hosts.
func hostnameInHosts(hostname string, hosts []string) bool {
	hostname = strings.ToLower(hostname)
	for _, p := range hosts {
		if p == hostname || fnmatch(hostname, p) {
			return true
		}
	}
	return false
}

// urlHostname returns urlparse(url).hostname: the host without a port or IPv6
// brackets, or "" when the URL has no host.
func urlHostname(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil || u == nil {
		return ""
	}
	return u.Hostname()
}

// ---------------------------------------------------------------------------
// fnmatch (Unix shell-style wildcards), ported from Python's fnmatch module
// ---------------------------------------------------------------------------

var fnmatchCache sync.Map // pattern string -> *regexp.Regexp (nil on translate failure)

// fnmatch reports whether name matches the shell-style pattern, matching
// fnmatch.fnmatch's `re.match(translate(pat), name)` (full-string, DOTALL).
// Callers lowercase both operands, matching the case-normalized POSIX behavior.
func fnmatch(name, pattern string) bool {
	re := fnmatchRegexp(pattern)
	if re == nil {
		return false
	}
	return re.MatchString(name)
}

func fnmatchRegexp(pattern string) *regexp.Regexp {
	if v, ok := fnmatchCache.Load(pattern); ok {
		re, _ := v.(*regexp.Regexp)
		return re
	}
	re, err := regexp.Compile(`(?s)\A(?:` + fnmatchTranslate(pattern) + `)\z`)
	if err != nil {
		re = nil
	}
	fnmatchCache.Store(pattern, re)
	return re
}

// fnmatchTranslate translates a shell pattern to a regexp body, following
// fnmatch.translate: `*` -> `.*`, `?` -> `.`, `[...]` character classes (with `!`
// negation), and re.escape for everything else. The non-greedy `*` optimization
// of CPython is omitted because it does not change full-match results.
func fnmatchTranslate(pat string) string {
	var res strings.Builder
	i, n := 0, len(pat)
	for i < n {
		c := pat[i]
		i++
		switch c {
		case '*':
			res.WriteString(".*")
		case '?':
			res.WriteString(".")
		case '[':
			j := i
			if j < n && pat[j] == '!' {
				j++
			}
			if j < n && pat[j] == ']' {
				j++
			}
			for j < n && pat[j] != ']' {
				j++
			}
			if j >= n {
				res.WriteString(`\[`)
			} else {
				stuff := strings.ReplaceAll(pat[i:j], `\`, `\\`)
				i = j + 1
				switch {
				case stuff == "":
					res.WriteString("(?!)")
				case stuff == "!":
					res.WriteString(".")
				default:
					if stuff[0] == '!' {
						stuff = "^" + stuff[1:]
					} else if stuff[0] == '^' || stuff[0] == '[' {
						stuff = `\` + stuff
					}
					res.WriteString("[" + stuff + "]")
				}
			}
		default:
			res.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return res.String()
}
