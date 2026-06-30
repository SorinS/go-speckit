// Package cli wires the cobra command tree that mirrors the Python Typer app
// (src/specify_cli/__init__.py). The binary entrypoint is cmd/specify.
package cli

import (
	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
)

// NewRootCmd builds the root "specify" command. Mirrors the Typer app with
// invoke_without_command=True: when no subcommand is given (and not --help/-h),
// the banner is shown.
func NewRootCmd() *cobra.Command {
	var showVersion bool

	root := &cobra.Command{
		Use:           "specify",
		Short:         "Setup tool for Specify spec-driven development projects",
		SilenceUsage:  true,
		SilenceErrors: true,
		// Disable cobra's automatic completion command (Typer app uses
		// add_completion=False).
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		RunE: func(cmd *cobra.Command, args []string) error {
			if showVersion {
				console.Print("specify " + version.Get())
				return nil
			}
			// No subcommand: show the banner and a usage hint.
			console.ShowBanner()
			console.PrintCentered("[dim]Run 'specify --help' for usage information[/dim]")
			console.Println()
			return nil
		},
	}

	root.PersistentFlags().BoolVarP(&showVersion, "version", "V", false, "Show version and exit.")

	root.AddCommand(
		newInitCmd(),
		newCheckCmd(),
		newVersionCmd(),
		newSelfCmd(),
		newExtensionCmd(),
		newIntegrationCmd(),
		newPresetCmd(),
		newBundleCmd(),
		newWorkflowCmd(),
	)
	return root
}
