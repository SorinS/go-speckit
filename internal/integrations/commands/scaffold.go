package intcommands

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/sorins/go-speckit/internal/console"
	intstate "github.com/sorins/go-speckit/internal/integrations/state"
)

// This file ports src/specify_cli/integrations/_scaffold_commands.py: scaffold.

func integrationScaffold(key, integrationType string) error {
	projectRoot, err := os.Getwd()
	if err != nil {
		projectRoot = "."
	}
	result, serr := intstate.ScaffoldIntegration(projectRoot, key, integrationType)
	if serr != nil {
		// Python catches (OSError, ValueError) and surfaces a clean CLI error.
		printErr(serr.Error())
		return exit(1)
	}

	console.Print("[green]Created integration scaffold:[/green] " + result.Key)
	console.Print("  " + relPosix(projectRoot, result.IntegrationFile))
	console.Print("  " + relPosix(projectRoot, result.TestFile))
	console.Println()
	console.Print("[bold]Next steps:[/bold]")
	for index, step := range result.NextSteps {
		console.Print(strconv.Itoa(index+1) + ". " + step)
	}
	return nil
}

// relPosix ports path.relative_to(project_root).as_posix().
func relPosix(projectRoot, path string) string {
	rel, err := filepath.Rel(projectRoot, path)
	if err != nil {
		rel = path
	}
	return filepath.ToSlash(rel)
}
