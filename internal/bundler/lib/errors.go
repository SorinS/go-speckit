// Package bundlerlib ports src/specify_cli/bundler/lib — the importable,
// Typer-free helper layer behind the `specify bundle` command group:
// project-root detection (project.py), SemVer parsing / constraint evaluation
// (versioning.py), and YAML/JSON read-write helpers with path confinement
// (yamlio.py).
//
// Error handling mirrors Python exactly: lib/project.py does
// `from .. import BundlerError`, so every actionable error raised here flows
// through the SINGLE bundler error type defined in the parent package
// (internal/bundler, the port of specify_cli.bundler.__init__). Routing through
// the parent's constructor — rather than a lib-local error type — is what keeps
// the sibling services (validator/primitives/resolver) and the CLI able to catch
// a *bundler.BundlerError raised by ParseVersion/ParseConstraint/LoadYAML/etc.
// via errors.As. The parent package (BundlerError + NewError) must exist at
// assembly time; the sibling models package already depends on it too.
package bundlerlib

import bundler "github.com/sorins/go-speckit/internal/bundler"

// newBundlerError constructs a bundler error through the parent package so all
// bundler errors share one type (faithful to Python's single BundlerError).
func newBundlerError(msg string) error { return bundler.NewError(msg) }
