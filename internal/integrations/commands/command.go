package intcommands

import (
	"strings"

	intstate "github.com/sorins/go-speckit/internal/integrations/state"
	"github.com/spf13/cobra"
)

// NewIntegrationCommand builds the full `specify integration` command group,
// mirroring the Python Typer integration_app (with its nested catalog group)
// registered in src/specify_cli/integrations/_commands.py. It exposes
// install / uninstall / list / status / use / search / info / switch / upgrade /
// scaffold and the catalog {list,add,remove} subtree, matching every Python
// subcommand name, flag, help string, and user-visible output line.
//
// Wiring: the integrate stage adds this command to internal/cli's root under the
// name "integration".
func NewIntegrationCommand() *cobra.Command {
	integrationCmd := &cobra.Command{
		Use:           "integration",
		Short:         "Manage coding agent integrations",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// integration install
	{
		var script string
		var force bool
		var integrationOptions string
		cmd := &cobra.Command{
			Use:   "install <key>",
			Short: "Install an integration into an existing project.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationInstall(args[0], script, force, optPtr(cmd, "integration-options", integrationOptions))
			},
		}
		cmd.Flags().StringVar(&script, "script", "", "Script type: sh or ps (default: from init-options.json or platform default)")
		cmd.Flags().BoolVar(&force, "force", false, "Allow multi-install when integrations are not declared safe")
		cmd.Flags().StringVar(&integrationOptions, "integration-options", "",
			`Options for the integration (e.g. --integration-options="--commands-dir .myagent/cmds")`)
		integrationCmd.AddCommand(cmd)
	}

	// integration uninstall
	{
		var force bool
		cmd := &cobra.Command{
			Use:   "uninstall [key]",
			Short: "Uninstall an integration, safely preserving modified files.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationUninstall(firstArg(args), force)
			},
		}
		cmd.Flags().BoolVar(&force, "force", false, "Remove files even if modified")
		integrationCmd.AddCommand(cmd)
	}

	// integration list
	{
		var catalog bool
		cmd := &cobra.Command{
			Use:   "list",
			Short: "List available integrations and installed status.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationList(catalog)
			},
		}
		cmd.Flags().BoolVar(&catalog, "catalog", false, "Browse full catalog (built-in + community)")
		integrationCmd.AddCommand(cmd)
	}

	// integration status
	{
		var jsonOutput bool
		cmd := &cobra.Command{
			Use:   "status",
			Short: "Report the current project's integration status without changing files.",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationStatus(jsonOutput)
			},
		}
		cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit machine-readable integration status.")
		integrationCmd.AddCommand(cmd)
	}

	// integration use
	{
		var force bool
		cmd := &cobra.Command{
			Use:   "use <key>",
			Short: "Set the default integration without uninstalling other integrations.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationUse(args[0], force)
			},
		}
		cmd.Flags().BoolVar(&force, "force", false,
			"Overwrite existing shared infrastructure files, including customizations, while changing the default")
		integrationCmd.AddCommand(cmd)
	}

	// integration search
	{
		var tag string
		var author string
		cmd := &cobra.Command{
			Use:   "search [query]",
			Short: "Search for integrations in the active catalog stack.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationSearch(firstArg(args), tag, author)
			},
		}
		cmd.Flags().StringVar(&tag, "tag", "", "Filter by tag")
		cmd.Flags().StringVar(&author, "author", "", "Filter by author")
		integrationCmd.AddCommand(cmd)
	}

	// integration info
	integrationCmd.AddCommand(&cobra.Command{
		Use:   "info <integration_id>",
		Short: "Show catalog details for a single integration.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return integrationInfo(args[0])
		},
	})

	// integration switch
	{
		var script string
		var force bool
		var refreshSharedInfra bool
		var integrationOptions string
		cmd := &cobra.Command{
			Use:   "switch <target>",
			Short: "Switch from the current integration to a different one.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationSwitch(args[0], script, force, refreshSharedInfra,
					optPtr(cmd, "integration-options", integrationOptions))
			},
		}
		cmd.Flags().StringVar(&script, "script", "", "Script type: sh or ps (default: from init-options.json or platform default)")
		cmd.Flags().BoolVar(&force, "force", false, "Force removal of modified files during uninstall of the previous integration")
		cmd.Flags().BoolVar(&refreshSharedInfra, "refresh-shared-infra", false,
			"Also overwrite shared infrastructure files even if you customized them (otherwise customizations are preserved)")
		cmd.Flags().StringVar(&integrationOptions, "integration-options", "", "Options for the target integration")
		integrationCmd.AddCommand(cmd)
	}

	// integration upgrade
	{
		var force bool
		var script string
		var integrationOptions string
		cmd := &cobra.Command{
			Use:   "upgrade [key]",
			Short: "Upgrade an integration by reinstalling with diff-aware file handling.",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationUpgrade(firstArg(args), force, script,
					optPtr(cmd, "integration-options", integrationOptions))
			},
		}
		cmd.Flags().BoolVar(&force, "force", false, "Force upgrade even if files are modified")
		cmd.Flags().StringVar(&script, "script", "", "Script type: sh or ps (default: from init-options.json or platform default)")
		cmd.Flags().StringVar(&integrationOptions, "integration-options", "", "Options for the integration")
		integrationCmd.AddCommand(cmd)
	}

	// integration scaffold
	{
		var integrationType string
		scaffoldTypes := intstate.SupportedIntegrationScaffoldTypes()
		cmd := &cobra.Command{
			Use:   "scaffold <key>",
			Short: "Create a minimal built-in integration package and test skeleton.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationScaffold(args[0], strings.ToLower(integrationType))
			},
		}
		cmd.Flags().StringVar(&integrationType, "type", "markdown",
			"Scaffold type: "+strings.Join(scaffoldTypes, ", "))
		integrationCmd.AddCommand(cmd)
	}

	// integration catalog ...
	integrationCmd.AddCommand(newIntegrationCatalogCommand())

	return integrationCmd
}

func newIntegrationCatalogCommand() *cobra.Command {
	catalogCmd := &cobra.Command{
		Use:           "catalog",
		Short:         "Manage integration catalog sources",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured integration catalog sources.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return integrationCatalogList()
		},
	})

	{
		var name string
		cmd := &cobra.Command{
			Use:   "add <url>",
			Short: "Add an integration catalog source to the project config.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return integrationCatalogAdd(args[0], name)
			},
		}
		cmd.Flags().StringVar(&name, "name", "", "Catalog name")
		catalogCmd.AddCommand(cmd)
	}

	catalogCmd.AddCommand(&cobra.Command{
		Use:   "remove <index>",
		Short: "Remove an integration catalog source by 0-based index.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index, err := parseIndexArg(args[0])
			if err != nil {
				return err
			}
			return integrationCatalogRemove(index)
		},
	})

	return catalogCmd
}

// firstArg returns args[0] or "" (mirrors an optional Typer argument default of
// None).
func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// optPtr returns a *string carrying the flag value when the flag was set on the
// command line, or nil (mirroring Typer's Optional[str] default of None).
func optPtr(cmd *cobra.Command, name, value string) *string {
	if cmd.Flags().Changed(name) {
		return &value
	}
	return nil
}
