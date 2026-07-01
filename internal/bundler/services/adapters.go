// This file ports adapters.py: concrete adapters for catalog fetching and
// primitive installation.
//
// These wire the bundler's injectable seams to the real environment:
//
//   - MakeCatalogFetcher returns an offline-first fetcher that reads built-in
//     catalogs and local/pinned file URLs without network, and falls back to a
//     timeout-bounded HTTP GET only for http(s):// sources.
//   - DefaultPrimitiveInstaller dispatches component install/remove to the
//     existing Spec Kit primitive machinery in-process.
package services

import (
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sorins/go-speckit/internal/authentication"
	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// builtinCatalogs mirrors _BUILTIN_CATALOGS: built-in catalog payloads ship
// empty by default; a host distribution can replace these with curated content.
// Keeping them here makes search/info work fully offline against the default
// stack.
var builtinCatalogs = map[string]map[string]any{
	"builtin://default": {
		"schema_version": "1.0",
		"catalog_url":    "builtin://default",
		"bundles":        map[string]any{},
	},
	"builtin://community": {
		"schema_version": "1.0",
		"catalog_url":    "builtin://community",
		"bundles":        map[string]any{},
	},
}

// httpTimeoutSeconds mirrors HTTP_TIMEOUT_SECONDS.
const httpTimeoutSeconds = 10

// windowsDrivePathRE mirrors _WINDOWS_DRIVE_RE: Windows absolute paths like
// `C:\catalog.json` parse with a single-letter scheme under urlparse; treat them
// as local files rather than URLs.
var windowsDrivePathRE = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

func isWindowsDrivePath(url string) bool {
	return windowsDrivePathRE.MatchString(url)
}

// fileURLToPath mirrors _file_url_to_path: convert a file:// URL to a local
// path, preserving netloc so UNC paths (file://server/share) and Windows drive
// URLs (file:///C:/x) resolve correctly.
func fileURLToPath(parsed *neturl.URL) string {
	netloc := parsed.Host
	path := parsed.Path
	// url2pathname percent-decodes; net/url already decodes parsed.Path.
	if netloc != "" && strings.ToLower(netloc) != "localhost" {
		// UNC share: file://server/share/... -> //server/share/...
		return filepath.FromSlash("//" + netloc + path)
	}
	// file:///C:/x -> parsed.Path is "/C:/x"; strip the leading slash so the
	// drive path is well-formed on Windows. On POSIX the path is used as-is.
	if len(path) >= 3 && path[0] == '/' && isWindowsDrivePath(path[1:]) {
		path = path[1:]
	}
	return filepath.FromSlash(path)
}

// validateRemoteURL mirrors _validate_remote_url: restrict remote catalogs to
// HTTPS (HTTP only for localhost) with a host.
func validateRemoteURL(sourceID, url string) error {
	parsed, err := neturl.Parse(url)
	if err != nil {
		return bundler.NewError(fmt.Sprintf(
			"Catalog '%s' URL must be a valid URL with a host: %s", sourceID, url))
	}
	host := parsed.Hostname()
	isLocalhost := host == "localhost" || host == "127.0.0.1" || host == "::1"
	scheme := parsed.Scheme
	if scheme != "https" && !(scheme == "http" && isLocalhost) {
		return bundler.NewError(fmt.Sprintf(
			"Catalog '%s' URL must use HTTPS (got %s://). HTTP is only allowed for localhost.",
			sourceID, scheme))
	}
	if parsed.Host == "" {
		return bundler.NewError(fmt.Sprintf(
			"Catalog '%s' URL must be a valid URL with a host: %s", sourceID, url))
	}
	return nil
}

// MakeCatalogFetcher mirrors make_catalog_fetcher: return a fetcher suitable for
// CatalogStack. When allowNetwork is false, http(s):// sources raise instead of
// touching the network (used by offline tests and --offline flows).
func MakeCatalogFetcher(allowNetwork bool) CatalogFetcher {
	return func(source models.CatalogSource) (any, error) {
		url := source.URL
		parsed, err := neturl.Parse(url)
		if err != nil {
			parsed = &neturl.URL{}
		}
		scheme := strings.ToLower(parsed.Scheme)

		switch {
		case scheme == "builtin":
			payload, ok := builtinCatalogs[url]
			if !ok {
				return nil, bundler.NewError(fmt.Sprintf("Unknown built-in catalog '%s'.", url))
			}
			return payload, nil

		case scheme == "file":
			path := fileURLToPath(parsed)
			if !auxExists(path) {
				return nil, bundler.NewError(fmt.Sprintf("Catalog file not found: %s", path))
			}
			return readLocalCatalog(path)

		case scheme == "" || isWindowsDrivePath(url):
			path := url
			if !auxExists(path) {
				return nil, bundler.NewError(fmt.Sprintf("Catalog file not found: %s", path))
			}
			return readLocalCatalog(path)

		case scheme == "http" || scheme == "https":
			if !allowNetwork {
				return nil, bundler.NewError(fmt.Sprintf(
					"Network access disabled; cannot fetch catalog '%s' from %s.",
					source.ID, url))
			}
			if err := validateRemoteURL(source.ID, url); err != nil {
				return nil, err
			}
			return httpGetJSON(source.ID, url)
		}

		return nil, bundler.NewError(fmt.Sprintf("Unsupported catalog URL scheme: %s", url))
	}
}

// readLocalCatalog reads a catalog file and parses it via loads_json with the
// file path as origin (mirrors `loads_json(path.read_text(...), origin=str(path))`).
func readLocalCatalog(path string) (any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, bundler.NewError(fmt.Sprintf("Could not read %s: %s", path, err))
	}
	return lib.LoadsJSON(string(raw), path)
}

// httpGetJSON mirrors _http_get_json: fetch catalog JSON over HTTP(S) via the
// shared authenticated client, re-validating the final URL after redirects.
func httpGetJSON(sourceID, url string) (any, error) {
	validateRedirect := func(_oldURL, newURL string) error {
		return validateRemoteURL(sourceID, newURL)
	}
	resp, err := authentication.OpenURL(url, httpTimeoutSeconds, nil, validateRedirect)
	if err != nil {
		var be *bundler.BundlerError
		if errors.As(err, &be) {
			return nil, err
		}
		return nil, bundler.NewError(fmt.Sprintf("Failed to fetch catalog from %s: %s", url, err))
	}
	defer resp.Close()
	finalURL := resp.GetURL()
	if err := validateRemoteURL(sourceID, finalURL); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp)
	if err != nil {
		return nil, bundler.NewError(fmt.Sprintf("Failed to fetch catalog from %s: %s", url, err))
	}
	return lib.LoadsJSON(string(raw), finalURL)
}

// DefaultPrimitiveInstaller mirrors the DefaultPrimitiveInstaller class: dispatch
// component install/remove to the existing primitive machinery.
//
// This adapter is intentionally thin: it owns no install logic of its own,
// delegating entirely to the per-primitive managers so the bundler honours
// Principle I (no duplicated primitive logic).
//
// allowNetwork mirrors the bundle command's --offline flag: when false,
// component kinds that can only be sourced from a remote catalog refuse rather
// than touching the network. Bundled presets/extensions still install offline.
type DefaultPrimitiveInstaller struct {
	allowNetwork bool
}

// NewDefaultPrimitiveInstaller mirrors DefaultPrimitiveInstaller.__init__.
func NewDefaultPrimitiveInstaller(allowNetwork bool) *DefaultPrimitiveInstaller {
	return &DefaultPrimitiveInstaller{allowNetwork: allowNetwork}
}

// IsInstalled mirrors is_installed.
func (d *DefaultPrimitiveInstaller) IsInstalled(projectRoot string, component models.ComponentRef) bool {
	manager, err := d.managerFor(component, projectRoot)
	if err != nil {
		return false
	}
	return manager.IsInstalled(component)
}

// Install mirrors install.
func (d *DefaultPrimitiveInstaller) Install(projectRoot string, component models.ComponentRef) error {
	manager, err := d.managerFor(component, projectRoot)
	if err != nil {
		return err
	}
	return manager.Install(component)
}

// Remove mirrors remove.
func (d *DefaultPrimitiveInstaller) Remove(projectRoot string, component models.ComponentRef) error {
	manager, err := d.managerFor(component, projectRoot)
	if err != nil {
		return err
	}
	return manager.Remove(component)
}

// managerFor mirrors _manager_for.
func (d *DefaultPrimitiveInstaller) managerFor(component models.ComponentRef, projectRoot string) (KindManager, error) {
	return PrimitiveManager(component.Kind, projectRoot, d.allowNetwork)
}
