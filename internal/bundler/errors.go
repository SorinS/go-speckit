// Package bundler ports src/specify_cli/bundler/__init__.py — the importable,
// Typer-free root of the Spec Kit bundler behind the `specify bundle` command
// group. It intentionally carries no CLI/cobra imports so the orchestration
// logic (models, lib, services) can be unit-tested independently of the command
// surface (Constitution Principle I). The CLI wiring lives in
// internal/bundler/commands (package bundlercommands).
//
// This root file exposes the single actionable error type shared across the
// whole bundler tree. Python declares `class BundlerError(Exception)` here and
// every sibling does `from .. import BundlerError`, so lib/project.py,
// lib/versioning.py, lib/yamlio.py, the models package, the services layer and
// the CLI all raise and catch ONE type. The Go port keeps that single-type
// invariant: `*bundler.BundlerError` is constructed via NewError and recovered
// via errors.As, letting the command layer print one clean stderr line and exit
// non-zero without leaking internals (Constitution Principle V — explicit,
// actionable errors).
package bundler

// BundlerError is the base class for all actionable bundler errors.
//
// Carrying a clean message lets the CLI layer print a single, user-facing line
// on stderr and exit non-zero without leaking a traceback (Constitution
// Principle V — explicit, actionable errors). It mirrors Python's
// BundlerError(Exception): the message is the str() of the exception.
type BundlerError struct {
	Message string
}

// Error implements the error interface, returning str(exc).
func (e *BundlerError) Error() string { return e.Message }

// NewError constructs a *BundlerError wrapping message. Every bundler package
// raises actionable errors through this single constructor so the CLI can
// recover them with errors.As(err, &*BundlerError), faithful to Python's single
// BundlerError type.
func NewError(message string) error { return &BundlerError{Message: message} }
