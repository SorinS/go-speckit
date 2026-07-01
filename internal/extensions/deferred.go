package extensions

// This file declares the deferred function hooks the extension subsystem uses
// to reach top-level specify_cli helpers that live in the CLI layer (not yet
// wired at package-init time). It mirrors the pattern used by
// registrar.ResolveActiveSkillsDir / registrar.SubstituteCoreTemplate: the CLI
// integrate stage assigns these before invoking manager operations that render
// or clean up extension skills.

// ResolveActiveSkillsDir is the deferred hook for specify_cli.resolve_active_skills_dir.
// It returns the resolved active skills directory and whether one was found
// (ok=false mirrors Python None); an error mirrors the (ValueError, OSError)
// the caller catches. When nil it behaves as "returned None" so skill
// registration is skipped.
var ResolveActiveSkillsDir func(projectRoot string) (dir string, ok bool, err error)

// PrintCLIWarning is the deferred hook for specify_cli._print_cli_warning. When
// nil the warning is silently dropped (skill/command registration still
// proceeds best-effort, matching the Python "continuing" behaviour).
//
// Parameters mirror the Python call sites:
//
//	_print_cli_warning(action, subject, target, exc, continuing=...)
var PrintCLIWarning func(action, subject, target string, err error, continuing string)

// printCLIWarning invokes the PrintCLIWarning hook when wired.
func printCLIWarning(action, subject, target string, err error, continuing string) {
	if PrintCLIWarning != nil {
		PrintCLIWarning(action, subject, target, err, continuing)
	}
}
