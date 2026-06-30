// Package console ports src/specify_cli/_console.py — the Rich/Typer console
// layer: the ASCII banner, the StepTracker tree, markup handling, and the
// interactive arrow-key selector.
//
// Parity note: Rich emits ANSI styling only when stdout is a TTY. When output
// is piped or redirected, Rich strips all styling and renders plain text at a
// fixed width of 80 columns. The golden reference outputs are captured piped,
// so this package mirrors that: styling is applied only on a TTY, and layout
// targets 80 columns when not a TTY.
package console

import (
	"os"
)

// Banner is the ASCII-art banner. Mirrors _console.BANNER (leading/trailing
// blank lines are stripped before rendering, as Python does with .strip()).
const Banner = `███████╗██████╗ ███████╗ ██████╗██╗███████╗██╗   ██╗
██╔════╝██╔══██╗██╔════╝██╔════╝██║██╔════╝╚██╗ ██╔╝
███████╗██████╔╝█████╗  ██║     ██║█████╗   ╚████╔╝
╚════██║██╔═══╝ ██╔══╝  ██║     ██║██╔══╝    ╚██╔╝
███████║██║     ███████╗╚██████╗██║██║        ██║
╚══════╝╚═╝     ╚══════╝ ╚═════╝╚═╝╚═╝        ╚═╝`

// Tagline mirrors _console.TAGLINE.
const Tagline = "GitHub Spec Kit - Spec-Driven Development Toolkit"

// bannerColors are the per-line styles used on a TTY (mirrors show_banner).
var bannerColors = []string{
	"bright_blue", "blue", "cyan", "bright_cyan", "white", "bright_white",
}

// ConsoleWidth is Rich's default render width when not attached to a TTY.
const ConsoleWidth = 80

// stdoutIsTTY reports whether stdout is an interactive terminal. Stdlib-only
// (character-device check) to keep this layer dependency-free.
func stdoutIsTTY() bool {
	info, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// width returns the effective render width. On a TTY the real terminal width is
// used when available (resolved in tty_*.go); otherwise the fixed 80-column
// fallback Rich uses for piped output.
func width() int {
	if stdoutIsTTY() {
		if w := terminalWidth(); w > 0 {
			return w
		}
	}
	return ConsoleWidth
}
