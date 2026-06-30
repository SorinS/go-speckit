// ports src/specify_cli/_utils.py (run_command, check_tool, and the Claude
// local-install path constants).
package util

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sorins/go-speckit/internal/console"
)

// ClaudeLocalPath and ClaudeNPMLocalPath are the two local install locations of
// the Claude CLI that may not be on PATH. Ports CLAUDE_LOCAL_PATH /
// CLAUDE_NPM_LOCAL_PATH (Path.home() / ".claude" / ...).
//
// See https://github.com/github/spec-kit/issues/123 and /issues/550.
var (
	ClaudeLocalPath    = claudeHomePath("claude")
	ClaudeNPMLocalPath = claudeHomePath("node_modules", ".bin", "claude")
)

func claudeHomePath(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	all := append([]string{home, ".claude", "local"}, parts...)
	return filepath.Join(all...)
}

// RunCommand runs a command without invoking a shell and optionally captures
// output. Ports run_command.
//
// shell=true is rejected with an error (the unsupported mode fails loudly rather
// than running with a different meaning). When capture is true, the trimmed
// stdout is returned. On a non-zero exit with checkReturn=true, red error lines
// are printed via the console and the error is returned.
func RunCommand(cmd []string, checkReturn, capture, shell bool) (string, error) {
	if shell {
		return "", errors.New("run_command() does not support shell=True; pass argv as a list")
	}
	if len(cmd) == 0 {
		return "", errors.New("run_command() requires a non-empty command")
	}

	c := exec.Command(cmd[0], cmd[1:]...)
	if capture {
		var stdout, stderr bytes.Buffer
		c.Stdout = &stdout
		c.Stderr = &stderr
		err := c.Run()
		if err != nil {
			if checkReturn {
				reportCommandError(cmd, err, stderr.String())
				return "", err
			}
			return strings.TrimSpace(stdout.String()), nil
		}
		return strings.TrimSpace(stdout.String()), nil
	}

	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	err := c.Run()
	if err != nil {
		if checkReturn {
			reportCommandError(cmd, err, "")
			return "", err
		}
		return "", nil
	}
	return "", nil
}

func reportCommandError(cmd []string, err error, stderr string) {
	console.Print("[red]Error running command:[/red] " + strings.Join(cmd, " "))
	console.Print("[red]Exit code:[/red] " + strconv.Itoa(exitCode(err)))
	if stderr != "" {
		console.Print("[red]Error output:[/red] " + stderr)
	}
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// CheckTool reports whether tool is installed, optionally updating tracker.
// Ports check_tool, including the per-integration executable resolution.
func CheckTool(tool string, tracker *console.StepTracker) bool {
	// Special handling for Claude CLI local installs that may not be on PATH.
	if tool == "claude" {
		if isFile(ClaudeLocalPath) || isFile(ClaudeNPMLocalPath) {
			if tracker != nil {
				tracker.Complete(tool, "available")
			}
			return true
		}
	}

	var found bool
	switch tool {
	case "kiro-cli":
		// Prefer kiro-cli; accept kiro as a compatibility fallback.
		found = which("kiro-cli") || which("kiro")
	case "rovodev":
		found = which("acli")
	default:
		found = which(tool)
	}

	if tracker != nil {
		if found {
			tracker.Complete(tool, "available")
		} else {
			tracker.Error(tool, "not found")
		}
	}

	return found
}

func which(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
