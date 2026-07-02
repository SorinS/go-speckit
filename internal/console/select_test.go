package console

import (
	"io"
	"os"
	"testing"
)

// withStdin runs fn with os.Stdin replaced by a pipe preloaded with input, and
// os.Stdout redirected to a discard pipe (to keep test output quiet). It returns
// fn's results. This exercises the same code path Windows uses, where raw mode
// is unavailable and SelectWithArrows falls back to selectLineFallback.
func withStdin(t *testing.T, input string, fn func() (string, error)) (string, error) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	outR, outW, _ := os.Pipe()
	origIn, origOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = origIn, origOut }()

	go func() { _, _ = io.Copy(io.Discard, outR) }()
	go func() { _, _ = io.WriteString(inW, input); _ = inW.Close() }()

	got, gerr := fn()
	_ = outW.Close()
	return got, gerr
}

func TestSelectLineFallback(t *testing.T) {
	opts := []Option{
		{Key: "copilot", Label: "GitHub Copilot"},
		{Key: "claude", Label: "Claude Code"},
		{Key: "gemini", Label: "Gemini CLI"},
	}

	cases := []struct {
		name    string
		input   string
		def     string
		want    string
		wantErr bool
	}{
		{"by number", "2\n", "copilot", "claude", false},
		{"by key", "gemini\n", "copilot", "gemini", false},
		{"empty selects default", "\n", "claude", "claude", false},
		{"whitespace trimmed", "  gemini  \n", "", "gemini", false},
		{"invalid then valid", "9\nnope\n1\n", "", "copilot", false},
		{"eof cancels", "", "copilot", "", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := withStdin(t, tc.input, func() (string, error) {
				return selectLineFallback(opts, "Choose an integration:", tc.def)
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got key %q", got)
				}
				var ce interface{ Code() int }
				if !asCoder(err, &ce) || ce.Code() != 1 {
					t.Fatalf("expected exit-code-1 error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// asCoder reports whether err implements Code() int, storing it in *target.
func asCoder(err error, target *interface{ Code() int }) bool {
	if c, ok := err.(interface{ Code() int }); ok {
		*target = c
		return true
	}
	return false
}
