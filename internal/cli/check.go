package cli

import (
	"os/exec"

	"github.com/sorins/go-speckit/internal/agents"
	"github.com/sorins/go-speckit/internal/console"
	"github.com/spf13/cobra"
)

// newCheckCmd ports the `check` command from __init__.py: verifies which agent
// CLIs and VS Code variants are installed.
func newCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Check that all required tools are installed.",
		RunE: func(cmd *cobra.Command, args []string) error {
			console.ShowBanner()
			console.Print("[bold]Checking for installed tools...[/bold]")
			console.Println()

			tracker := console.NewStepTracker("Check Available Tools")
			anyFound := false

			for _, meta := range agents.Registry() {
				if meta.Key == "generic" {
					continue // Generic is not a real agent to check.
				}
				tracker.Add(meta.Key, meta.Config.Name)
				if meta.Config.RequiresCLI {
					if checkTool(meta.Key, tracker) {
						anyFound = true
					}
				} else {
					tracker.Skip(meta.Key, "IDE-based, no CLI check")
				}
			}

			// VS Code variants (not in the agent registry).
			tracker.Add("code", "Visual Studio Code")
			checkTool("code", tracker)
			tracker.Add("code-insiders", "Visual Studio Code Insiders")
			checkTool("code-insiders", tracker)

			console.Print(tracker.Render())
			console.Println()
			console.Print("[bold green]Specify CLI is ready to use![/bold green]")
			if !anyFound {
				console.Print("[dim]Tip: Install a coding agent for the best experience[/dim]")
			}
			console.Print("[dim]Tip: Run 'specify self check' to verify you have the latest CLI version[/dim]")
			return nil
		},
	}
}

// checkTool reports whether an executable is on PATH, updating the tracker.
// Mirrors _utils.check_tool's tracker behavior.
func checkTool(tool string, tracker *console.StepTracker) bool {
	if _, err := exec.LookPath(tool); err == nil {
		tracker.Complete(tool, "available")
		return true
	}
	tracker.Error(tool, "not found")
	return false
}
