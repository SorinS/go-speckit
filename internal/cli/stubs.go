package cli

import (
	"io"

	"github.com/sorins/go-speckit/internal/authentication"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/extensions"
	"github.com/sorins/go-speckit/internal/githubhttp"
	intcatalog "github.com/sorins/go-speckit/internal/integrations/catalog"
	intcommands "github.com/sorins/go-speckit/internal/integrations/commands"
	"github.com/sorins/go-speckit/internal/presets"
	"github.com/sorins/go-speckit/internal/registrar"
	"github.com/sorins/go-speckit/internal/workflows"
	// Blank import so the eleven built-in workflow step types self-register via
	// their package init() functions. package internal/workflows/steps imports
	// package internal/workflows, so this side-effecting import must live in a
	// consumer (internal/cli) rather than in the workflows package itself,
	// which would form an import cycle. See the wiring note atop
	// internal/workflows/commands.go.
	_ "github.com/sorins/go-speckit/internal/workflows/steps"
	"github.com/spf13/cobra"
)

// init wires the cross-package HTTP hooks that the catalog / install code paths
// reach for. These packages are deliberately free of a hard dependency on the
// authentication layer (see the hook docs in workflows/catalog.go,
// workflows/commands.go and integrations/catalog/catalog.go); the CLI is the
// composition root that injects the real implementations.
//
// Every catalog hook corresponds to specify_cli.authentication.http.open_url;
// the authenticated fetch, provider-host allowlist, and GitHub release-asset
// resolution are all supplied here from internal/authentication and
// internal/githubhttp.
func init() {
	// Header-less authenticated fetch used by catalog downloads
	// (open_url(url, timeout)). authentication.Response implements the Read /
	// Close / GetURL surface both CatalogResponse interfaces require. A nil
	// redirectValidator follows redirects; the catalog code re-validates the
	// final URL via GetURL(), matching the Python flow.
	workflows.OpenURL = func(rawurl string, timeout int) (workflows.CatalogResponse, error) {
		resp, err := authentication.OpenURL(rawurl, timeout, nil, nil)
		if err != nil {
			return nil, err
		}
		return resp, nil
	}
	intcatalog.OpenURL = func(rawurl string, timeout int) (intcatalog.CatalogResponse, error) {
		resp, err := authentication.OpenURL(rawurl, timeout, nil, nil)
		if err != nil {
			return nil, err
		}
		return resp, nil
	}

	// Header-carrying authenticated fetch used by `workflow add` / `workflow
	// step add` (open_url(url, timeout, extra_headers=...)).
	workflows.FetchURL = func(rawurl string, timeout int, extraHeaders map[string]string) (workflows.CatalogResponse, error) {
		resp, err := authentication.OpenURL(rawurl, timeout, extraHeaders, nil)
		if err != nil {
			return nil, err
		}
		return resp, nil
	}

	// github_provider_hosts(): the trusted GitHub / GHES host allowlist.
	workflows.GitHubProviderHosts = authentication.GithubProviderHosts

	// resolve_active_skills_dir: the preset/extension skill-registration paths
	// reach for the top-level specify_cli helper through these deferred hooks.
	// registrar.SubstituteCoreTemplate is wired analogously by internal/presets;
	// these three complete the "CLI integrate stage assigns these" contract so
	// installing a preset/extension that ships agent skills registers them.
	registrar.ResolveActiveSkillsDir = resolveActiveSkillsDir
	extensions.ResolveActiveSkillsDir = resolveActiveSkillsDir

	// _print_cli_warning: extension skill/command registration emits best-effort
	// warnings through this hook (identical signature to the local helper).
	extensions.PrintCLIWarning = printCLIWarning

	// resolve_github_release_asset_api_url(url, open_url, timeout, github_hosts):
	// map a GitHub release/download URL to its REST API asset URL, or "" when the
	// URL is not a resolvable GitHub asset.
	workflows.ResolveGitHubReleaseAssetURL = func(rawurl string, timeout int, githubHosts []string) string {
		openFn := func(u string, t int) (io.ReadCloser, error) {
			resp, err := authentication.OpenURL(u, t, nil, nil)
			if err != nil {
				return nil, err
			}
			return resp, nil
		}
		apiURL, ok := githubhttp.ResolveGithubReleaseAssetAPIURL(rawurl, openFn, timeout, githubHosts)
		if !ok {
			return ""
		}
		return apiURL
	}
}

// These commands carry the faithful CLI surface (names + help text matching the
// Python Typer app) but are implemented in later porting phases. Each currently
// reports that it is not yet implemented in this Go port.
//
// TODO(port): implement bodies — see PORTING.md phases P5–P11.

func notImplemented(name string) func(*cobra.Command, []string) error {
	return func(*cobra.Command, []string) error {
		console.Print("[yellow]'" + name + "' is not yet implemented in the Go port.[/yellow]")
		return errExit(1)
	}
}

func newExtensionCmd() *cobra.Command {
	return extensions.NewExtensionCommand()
}

func newIntegrationCmd() *cobra.Command {
	return intcommands.NewIntegrationCommand()
}

func newPresetCmd() *cobra.Command {
	return presets.NewPresetCommand()
}

func newBundleCmd() *cobra.Command {
	return &cobra.Command{Use: "bundle", Short: "Discover, install, and author Spec Kit bundles", RunE: notImplemented("bundle")}
}

func newWorkflowCmd() *cobra.Command {
	return workflows.NewWorkflowCommand()
}
