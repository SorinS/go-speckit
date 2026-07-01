package cli

import (
	"github.com/sorins/go-speckit/internal/console"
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

func newInitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a new Specify project.",
		RunE:  notImplemented("init"),
	}
	return cmd
}

func newSelfCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "self",
		Short: "Manage the specify CLI itself: check for newer releases, preview upgrades with --dry-run, and upgrade in place.",
	}
	cmd.AddCommand(&cobra.Command{Use: "check", Short: "Check for a newer release.", RunE: notImplemented("self check")})
	cmd.AddCommand(&cobra.Command{Use: "upgrade", Short: "Upgrade the CLI in place.", RunE: notImplemented("self upgrade")})
	return cmd
}

func newExtensionCmd() *cobra.Command {
	return &cobra.Command{Use: "extension", Short: "Manage spec-kit extensions", RunE: notImplemented("extension")}
}

func newIntegrationCmd() *cobra.Command {
	return &cobra.Command{Use: "integration", Short: "Manage coding agent integrations", RunE: notImplemented("integration")}
}

func newPresetCmd() *cobra.Command {
	return &cobra.Command{Use: "preset", Short: "Manage spec-kit presets", RunE: notImplemented("preset")}
}

func newBundleCmd() *cobra.Command {
	return &cobra.Command{Use: "bundle", Short: "Discover, install, and author Spec Kit bundles", RunE: notImplemented("bundle")}
}

func newWorkflowCmd() *cobra.Command {
	return workflows.NewWorkflowCommand()
}
