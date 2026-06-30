// Command specify is the Go port of the GitHub Spec Kit `specify` CLI
// (originally src/specify_cli in spec-kit). See PORTING.md.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/sorins/go-speckit/internal/cli"
)

func main() {
	root := cli.NewRootCmd()
	if err := root.Execute(); err != nil {
		var ee interface{ Code() int }
		if errors.As(err, &ee) {
			os.Exit(ee.Code())
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
