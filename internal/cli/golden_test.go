package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// was written. The console package writes directly to os.Stdout, so this lets
// us assert byte-for-byte parity with the reference (Python) golden outputs.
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

func runCmd(args ...string) {
	root := NewRootCmd()
	root.SetArgs(args)
	_ = root.Execute()
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return string(b)
}

// TestVersionFeaturesJSON asserts exact parity with the Python tool's
// `version --features --json` output.
func TestVersionFeaturesJSON(t *testing.T) {
	got := captureStdout(t, func() { runCmd("version", "--features", "--json") })
	want := golden(t, "version_features.json")
	if got != want {
		t.Errorf("version --features --json mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// TestRootNoArgsBanner asserts exact parity with the Python tool's no-argument
// banner output (fully deterministic — no runtime-specific rows).
func TestRootNoArgsBanner(t *testing.T) {
	got := captureStdout(t, func() { runCmd() })
	want := golden(t, "root_noargs.txt")
	if got != want {
		t.Errorf("no-args banner mismatch:\n got:\n%s\nwant:\n%s", got, want)
	}
}
