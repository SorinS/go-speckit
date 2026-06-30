package cli

import (
	"encoding/json"
	"fmt"
	"runtime"

	"github.com/sorins/go-speckit/internal/console"
	"github.com/sorins/go-speckit/internal/version"
	"github.com/spf13/cobra"
)

// newVersionCmd ports the `version` command from __init__.py.
func newVersionCmd() *cobra.Command {
	var features bool
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "version",
		Short: "Display version and system information.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cliVersion := version.Get()

			if jsonOutput && !features {
				console.Print("[red]Error:[/red] --json requires --features.")
				return errExit(1)
			}

			if features {
				caps := version.FeatureCapabilities()
				if jsonOutput {
					payload := featuresJSON(cliVersion, caps)
					out, _ := json.MarshalIndent(payload, "", "  ")
					fmt.Println(string(out))
					return nil
				}
				console.Print(fmt.Sprintf("Spec Kit CLI: %s", cliVersion))
				console.Println()
				console.Print("Features:")
				for _, c := range caps {
					label := spaceUnderscores(c.Key)
					console.Print(fmt.Sprintf("- %s: %s", label, yesNo(c.Enabled)))
				}
				return nil
			}

			console.ShowBanner()
			rows := [][2]string{
				{"CLI Version", cliVersion},
				{"", ""},
				{"Go", runtime.Version()},
				{"Platform", platformName()},
				{"Architecture", runtime.GOARCH},
				{"OS Version", osVersion()},
			}
			grid := console.KeyValueGrid(rows, "cyan", "white")
			console.Print(console.Panel("[bold cyan]Specify CLI Information[/bold cyan]", grid))
			console.Println()
			return nil
		},
	}
	cmd.Flags().BoolVar(&features, "features", false, "Show local CLI feature capabilities.")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit feature capabilities as JSON. Requires --features.")
	return cmd
}

// featuresJSON builds the --features --json payload preserving capability order.
func featuresJSON(ver string, caps []version.FeatureCapability) *orderedFeatures {
	of := &orderedFeatures{Version: ver}
	for _, c := range caps {
		of.Features.set(c.Key, c.Enabled)
	}
	return of
}

func spaceUnderscores(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '_' {
			out = append(out, ' ')
		} else {
			out = append(out, s[i])
		}
	}
	return string(out)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
