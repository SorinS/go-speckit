package authentication

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsValidHostPattern(t *testing.T) {
	cases := map[string]bool{
		"github.com":         true,
		"*.example.com":      true,
		"*github.com":        false,
		"*.*.example.com":    false,
		"foo.bar.baz":        true,
		"*.visualstudio.com": true,
	}
	for pat, want := range cases {
		if got := isValidHostPattern(pat); got != want {
			t.Errorf("isValidHostPattern(%q)=%v want %v", pat, got, want)
		}
	}
}

func TestFnmatch(t *testing.T) {
	type tc struct {
		name, pat string
		want      bool
	}
	for _, c := range []tc{
		{"a.example.com", "*.example.com", true},
		{"a.b.example.com", "*.example.com", true},
		{"example.com", "*.example.com", false},
		{"a.example.com.evil.com", "*.example.com", false},
		{"github.com", "github.com", true},
		{"api.github.com", "github.com", false},
	} {
		if got := fnmatch(c.name, c.pat); got != c.want {
			t.Errorf("fnmatch(%q,%q)=%v want %v", c.name, c.pat, got, c.want)
		}
	}
}

func TestProviderHeaders(t *testing.T) {
	gh := GetProvider("github")
	h, err := gh.AuthHeaders("tok", "bearer")
	if err != nil || h["Authorization"] != "Bearer tok" {
		t.Fatalf("github bearer: %v %v", h, err)
	}
	if _, err := gh.AuthHeaders("tok", "basic-pat"); err == nil ||
		err.Error() != "GitHubAuth does not support auth scheme 'basic-pat'" {
		t.Fatalf("github unsupported scheme err=%v", err)
	}

	ado := GetProvider("azure-devops")
	h, _ = ado.AuthHeaders("PAT", "basic-pat")
	// base64(":PAT") == "OlBBVA=="
	if h["Authorization"] != "Basic OlBBVA==" {
		t.Fatalf("ado basic-pat: %v", h)
	}
	h, _ = ado.AuthHeaders("tok", "azure-cli")
	if h["Authorization"] != "Bearer tok" {
		t.Fatalf("ado azure-cli: %v", h)
	}
}

func TestLoadAuthConfigErrors(t *testing.T) {
	write := func(content string) string {
		p := filepath.Join(t.TempDir(), "auth.json")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct{ content, wantErr string }{
		{`[]`, "auth.json must be a JSON object, got list"},
		{`{}`, "auth.json must contain a 'providers' array"},
		{`{"providers":[{"hosts":[],"provider":"github","auth":"bearer","token":"x"}]}`,
			"providers[0]: 'hosts' must be a non-empty array"},
		{`{"providers":[{"hosts":["*github.com"],"provider":"github","auth":"bearer","token":"x"}]}`,
			"providers[0]: invalid host pattern '*github.com'. Only exact hostnames or '*.suffix' forms are allowed (e.g. 'github.com' or '*.visualstudio.com')."},
		{`{"providers":[{"hosts":["github.com"],"provider":"nope","auth":"bearer","token":"x"}]}`,
			"providers[0]: unknown provider 'nope'; registered: ['azure-devops', 'github']"},
		{`{"providers":[{"hosts":["github.com"],"provider":"github","auth":"basic-pat","token":"x"}]}`,
			"providers[0]: provider 'github' does not support auth scheme 'basic-pat'; supported: ['bearer']"},
		{`{"providers":[{"hosts":["github.com"],"provider":"github","auth":"bearer"}]}`,
			"providers[0]: auth='bearer' requires 'token' or 'token_env'"},
		{`{"providers":[{"hosts":["dev.azure.com"],"provider":"azure-devops","auth":"azure-ad"}]}`,
			"providers[0]: auth='azure-ad' requires 'tenant_id', 'client_id', and 'client_secret_env'"},
	}
	for _, c := range cases {
		_, err := LoadAuthConfig(write(c.content))
		if err == nil || err.Error() != c.wantErr {
			t.Errorf("content %s\n got err=%v\nwant %q", c.content, err, c.wantErr)
		}
	}
}

func TestLoadAuthConfigValid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "auth.json")
	os.WriteFile(p, []byte(`{"providers":[{"hosts":["Github.COM","*.example.com"],"provider":"github","auth":"bearer","token":"  abc  "}]}`), 0o600)
	entries, err := LoadAuthConfig(p)
	if err != nil || len(entries) != 1 {
		t.Fatalf("err=%v entries=%v", err, entries)
	}
	e := entries[0]
	if e.Hosts[0] != "github.com" || e.Hosts[1] != "*.example.com" {
		t.Errorf("hosts not normalized: %v", e.Hosts)
	}
	// resolve_token strips whitespace
	if tok := GetProvider("github").ResolveToken(e); tok != "abc" {
		t.Errorf("token=%q", tok)
	}
	if got := findEntriesForURL("https://sub.example.com/x", entries); len(got) != 1 {
		t.Errorf("findEntriesForURL match failed: %v", got)
	}
	if got := findEntriesForURL("https://other.com/x", entries); len(got) != 0 {
		t.Errorf("findEntriesForURL should not match: %v", got)
	}
}

func TestMissingFileReturnsNil(t *testing.T) {
	entries, err := LoadAuthConfig(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil || entries != nil {
		t.Fatalf("err=%v entries=%v", err, entries)
	}
}

// TestOpenURL401Fallthrough verifies that a 401 on the first (only) matching
// entry falls through to an unauthenticated attempt.
func TestOpenURL401Fallthrough(t *testing.T) {
	t.Cleanup(ClearConfigOverride)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, "public-body")
	}))
	defer srv.Close()

	host := strings.TrimPrefix(srv.URL, "http://")
	host = strings.Split(host, ":")[0]
	SetConfigOverride([]AuthConfigEntry{{
		Hosts: []string{host}, Provider: "github", Auth: "bearer", Token: "sekret",
	}})

	resp, err := OpenURL(srv.URL, 10, nil, nil)
	if err != nil {
		t.Fatalf("OpenURL err=%v", err)
	}
	defer resp.Close()
	b, _ := io.ReadAll(resp)
	if string(b) != "public-body" {
		t.Fatalf("body=%q", b)
	}
}

// TestOpenURLRedirectCarriesAuthToTrustedHost verifies auth is sent to the first
// host and carried across a redirect whose target host is also trusted.
func TestOpenURLRedirectCarriesAuthToTrustedHost(t *testing.T) {
	t.Cleanup(ClearConfigOverride)

	var otherAuth string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAuth = r.Header.Get("Authorization")
		io.WriteString(w, "final")
	}))
	defer other.Close()

	var firstAuth string
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer first.Close()

	// Both httptest servers share host 127.0.0.1, which is the trusted host.
	host := strings.Split(strings.TrimPrefix(first.URL, "http://"), ":")[0]
	SetConfigOverride([]AuthConfigEntry{{
		Hosts: []string{host}, Provider: "github", Auth: "bearer", Token: "sekret",
	}})

	resp, err := OpenURL(first.URL, 10, nil, nil)
	if err != nil {
		t.Fatalf("OpenURL err=%v", err)
	}
	resp.Close()
	if firstAuth != "Bearer sekret" {
		t.Errorf("first host should get auth, got %q", firstAuth)
	}
	if otherAuth != "Bearer sekret" {
		t.Errorf("trusted redirect target should keep auth, got %q", otherAuth)
	}
	if resp.GetURL() != other.URL {
		t.Errorf("GetURL=%q want %q", resp.GetURL(), other.URL)
	}
}

// TestCheckRedirectAuthRules directly exercises the ported _StripAuthOnRedirect
// logic: keep auth on a trusted, non-downgrading redirect; strip it when the new
// host is untrusted, on HTTPS downgrade, and once dropped on a prior hop.
func TestCheckRedirectAuthRules(t *testing.T) {
	mkReq := func(rawurl, auth string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, rawurl, nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		return r
	}
	hosts := []string{"trusted.example.com", "*.trusted.example.com"}

	// Trusted target, HTTPS -> HTTPS: auth carried forward.
	cr := newCheckRedirect(hosts, nil)
	prev := mkReq("https://trusted.example.com/a", "Bearer T")
	next := mkReq("https://sub.trusted.example.com/b", "Bearer T")
	if err := cr(next, []*http.Request{prev}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("Authorization") != "Bearer T" {
		t.Errorf("trusted redirect: auth=%q want Bearer T", next.Header.Get("Authorization"))
	}

	// Untrusted target: auth stripped.
	next = mkReq("https://evil.com/b", "Bearer T")
	if err := cr(next, []*http.Request{prev}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("Authorization") != "" {
		t.Errorf("untrusted redirect: auth should be stripped, got %q", next.Header.Get("Authorization"))
	}

	// HTTPS -> HTTP downgrade to a trusted host: auth stripped.
	next = mkReq("http://trusted.example.com/b", "Bearer T")
	if err := cr(next, []*http.Request{prev}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("Authorization") != "" {
		t.Errorf("downgrade: auth should be stripped, got %q", next.Header.Get("Authorization"))
	}

	// Once dropped on a prior hop, auth is not resurrected on a later trusted hop.
	prevDropped := mkReq("https://evil.com/b", "") // no auth (already stripped)
	next = mkReq("https://trusted.example.com/c", "")
	if err := cr(next, []*http.Request{prev, prevDropped}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("Authorization") != "" {
		t.Errorf("resurrection: auth should stay dropped, got %q", next.Header.Get("Authorization"))
	}
}

// TestRedirectValidatorRejects verifies a redirect validator error aborts the
// request rather than being swallowed as an auth fallthrough.
func TestRedirectValidatorRejects(t *testing.T) {
	t.Cleanup(ClearConfigOverride)
	SetConfigOverride(nil)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "final")
	}))
	defer target.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer first.Close()

	sentinel := "rejected by validator"
	_, err := OpenURL(first.URL, 10, nil, func(oldURL, newURL string) error {
		return &HTTPError{Code: 0, Reason: sentinel}
	})
	if err == nil || !strings.Contains(err.Error(), sentinel) {
		t.Fatalf("want validator rejection, got %v", err)
	}
}

func TestOpenURLHTTPErrorNonAuth(t *testing.T) {
	t.Cleanup(ClearConfigOverride)
	SetConfigOverride(nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := OpenURL(srv.URL, 10, nil, nil)
	he, ok := err.(*HTTPError)
	if !ok || he.Code != 404 {
		t.Fatalf("want HTTPError 404, got %v", err)
	}
}
