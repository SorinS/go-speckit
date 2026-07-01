package intcommands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// captureStdout runs fn and returns whatever it wrote to os.Stdout (the console
// package writes directly to os.Stdout).
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	fn()
	_ = w.Close()
	os.Stdout = orig
	return <-done
}

func chdir(t *testing.T, dir string) func() {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() { _ = os.Chdir(orig) }
}

func specifyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".specify"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func codeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a non-nil error carrying an exit code")
	}
	var ee interface{ Code() int }
	if !errors.As(err, &ee) {
		t.Fatalf("error %v does not satisfy interface{ Code() int }", err)
	}
	return ee.Code()
}

func TestCommandTreeShape(t *testing.T) {
	cmd := NewIntegrationCommand()
	if cmd.Use != "integration" {
		t.Fatalf("group Use = %q", cmd.Use)
	}
	if cmd.Short != "Manage coding agent integrations" {
		t.Fatalf("group Short = %q", cmd.Short)
	}
	want := map[string]bool{
		"install": true, "uninstall": true, "list": true, "status": true,
		"use": true, "search": true, "info": true, "switch": true,
		"upgrade": true, "scaffold": true, "catalog": true,
	}
	got := map[string]bool{}
	for _, sub := range cmd.Commands() {
		got[sub.Name()] = true
		if sub.Name() == "catalog" {
			catSubs := map[string]bool{}
			for _, c := range sub.Commands() {
				catSubs[c.Name()] = true
			}
			for _, n := range []string{"list", "add", "remove"} {
				if !catSubs[n] {
					t.Errorf("missing catalog subcommand %q", n)
				}
			}
			if sub.Short != "Manage integration catalog sources" {
				t.Errorf("catalog Short = %q", sub.Short)
			}
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("missing subcommand %q", name)
		}
	}
	if len(got) != len(want) {
		t.Errorf("subcommand set mismatch: got %v", got)
	}
}

// TestExecuteUnknownInstall drives the real cobra path: arg validation, dispatch,
// and exit-code propagation. `install <bad>` errors before touching the
// filesystem.
func TestExecuteUnknownInstall(t *testing.T) {
	restore := chdir(t, specifyDir(t))
	defer restore()

	var execErr error
	out := captureStdout(t, func() {
		cmd := NewIntegrationCommand()
		cmd.SetArgs([]string{"install", "zzznotreal"})
		execErr = cmd.Execute()
	})
	if got := codeOf(t, execErr); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(out, "Unknown integration 'zzznotreal'") {
		t.Errorf("missing unknown-integration line, got:\n%s", out)
	}
	if !strings.Contains(out, "Available integrations:") {
		t.Errorf("missing available-integrations line, got:\n%s", out)
	}
}

// TestExecuteUseNotInstalled exercises the not-installed branch of `use`, which
// exits 1 before any filesystem mutation.
func TestExecuteUseNotInstalled(t *testing.T) {
	restore := chdir(t, specifyDir(t))
	defer restore()

	var execErr error
	out := captureStdout(t, func() {
		cmd := NewIntegrationCommand()
		cmd.SetArgs([]string{"use", "claude"})
		execErr = cmd.Execute()
	})
	if got := codeOf(t, execErr); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(out, "Integration 'claude' is not installed.") {
		t.Errorf("missing not-installed line, got:\n%s", out)
	}
}

// TestExecuteNotSpecifyProject verifies requireSpecifyProject fires through the
// cobra path when run outside a spec-kit project.
func TestExecuteNotSpecifyProject(t *testing.T) {
	restore := chdir(t, t.TempDir()) // no .specify
	defer restore()

	var execErr error
	out := captureStdout(t, func() {
		cmd := NewIntegrationCommand()
		cmd.SetArgs([]string{"list"})
		execErr = cmd.Execute()
	})
	if got := codeOf(t, execErr); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(out, "Not a spec-kit project (no .specify/ directory)") {
		t.Errorf("missing not-a-project line, got:\n%s", out)
	}
}

// TestOptPtr confirms the Optional[str] semantics: a set flag (even empty)
// yields a non-nil pointer; an unset flag yields nil.
func TestOptPtr(t *testing.T) {
	run := func(args []string) (sawNonNil bool) {
		c := &cobra.Command{Use: "x"}
		var v string
		c.Flags().StringVar(&v, "integration-options", "", "")
		c.RunE = func(cmd *cobra.Command, _ []string) error {
			sawNonNil = optPtr(cmd, "integration-options", v) != nil
			return nil
		}
		c.SetArgs(args)
		if err := c.Execute(); err != nil {
			t.Fatalf("execute: %v", err)
		}
		return sawNonNil
	}
	if !run([]string{"--integration-options", ""}) {
		t.Errorf("flag set to empty string should yield a non-nil pointer")
	}
	if run(nil) {
		t.Errorf("unset flag should yield a nil pointer")
	}
}

func TestStatusJSONMissingState(t *testing.T) {
	restore := chdir(t, specifyDir(t))
	defer restore()

	out := captureStdout(t, func() {
		_ = integrationStatus(true)
	})

	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("status --json produced invalid JSON: %v\n%s", err, out)
	}
	if _, ok := payload["status"]; !ok {
		t.Errorf("missing status key")
	}
	if _, ok := payload["findings"]; !ok {
		t.Errorf("missing findings key")
	}
	if !strings.Contains(out, "\n  \"status\":") {
		t.Errorf("expected indent-2 formatting, got:\n%s", out)
	}
	if strings.Contains(out, "\\u003c") || strings.Contains(out, "\\u0026") {
		t.Errorf("HTML escaping leaked into JSON:\n%s", out)
	}
}
