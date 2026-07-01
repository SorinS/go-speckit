package console

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Option is a single selectable entry in SelectWithArrows. Key is the value
// returned when the row is chosen; Label is the human-readable description shown
// in parentheses. Callers pass an ordered slice (Python passes an ordered dict),
// and the on-screen order matches the slice order.
type Option struct{ Key, Label string }

// selectExit carries a process exit code up to main, mirroring
// `raise typer.Exit(code=1)`. main.go dispatches on any error implementing
// Code() int, so returning this maps a cancelled selection to exit status 1.
type selectExit struct{ code int }

func (e selectExit) Error() string { return fmt.Sprintf("exit %d", e.code) }
func (e selectExit) Code() int     { return e.code }

// SelectWithArrows presents an interactive arrow-key selection panel and returns
// the chosen option Key. Mirrors _console.select_with_arrows: a Rich Panel whose
// title is promptText, with a "▶" marker on the current row, "[key] (label)"
// rows, and a navigation hint. Up/Ctrl-P and Down/Ctrl-N move the cursor
// (wrapping), Enter selects, and Esc or Ctrl-C cancel — printing
// "[yellow]Selection cancelled[/yellow]" and returning an error that maps to
// exit code 1.
//
// This is an interactive, TTY-only affordance (init only calls it when running
// interactively); non-TTY callers won't invoke it.
//
// Parity note: readchar on POSIX blocks after reading a bare ESC (it always
// reads a second byte), so its 2-byte result never equals key.ESC and the
// Esc-cancel branch is effectively dead on POSIX. The task specifies a working
// Esc, matching the on-screen "Esc to cancel" hint, so this port makes Esc
// functional via a short VTIME timeout after the ESC byte.
func SelectWithArrows(options []Option, promptText, defaultKey string) (string, error) {
	if len(options) == 0 {
		return "", fmt.Errorf("select_with_arrows() requires at least one option.")
	}

	selectedIndex := 0
	if defaultKey != "" {
		for i, o := range options {
			if o.Key == defaultKey {
				selectedIndex = i
				break
			}
		}
	}

	// console.print() — a blank line above the panel, emitted before the live
	// region so it survives the transient erase on exit.
	Println()

	fd := int(os.Stdin.Fd())
	restore, raw := enterRaw(fd)
	if raw {
		defer restore()
	}

	// transient mirrors `_transient = sys.platform != "win32"`: the panel is
	// erased from the screen when the selection ends.
	transient := runtime.GOOS != "windows"
	tty := stdoutIsTTY()

	lines := renderSelect(options, promptText, selectedIndex)
	printFreshPanel(lines)

	cancel := func() (string, error) {
		if tty && transient {
			eraseRegion(len(lines))
		}
		// console.print("\n[yellow]Selection cancelled[/yellow]")
		Println()
		Print("[yellow]Selection cancelled[/yellow]")
		return "", selectExit{code: 1}
	}

	for {
		action, interrupted := readAction(fd)
		if interrupted { // Ctrl-C — KeyboardInterrupt in Python.
			return cancel()
		}
		switch action {
		case "up":
			selectedIndex = (selectedIndex - 1 + len(options)) % len(options)
		case "down":
			selectedIndex = (selectedIndex + 1) % len(options)
		case "enter":
			if tty && transient {
				eraseRegion(len(lines))
			}
			return options[selectedIndex].Key, nil
		case "escape":
			return cancel()
		}
		// up/down and any unrecognized key fall through to a redraw, mirroring
		// the Python loop's trailing live.update().
		lines = renderSelect(options, promptText, selectedIndex)
		if tty {
			redrawPanel(lines)
		} else {
			printFreshPanel(lines)
		}
	}
}

// ---------------------------------------------------------------------------
// Panel rendering
// ---------------------------------------------------------------------------

// renderSelect builds the full multi-line selection panel (with Rich markup) for
// the given selected index. Mirrors create_selection_panel: a Table.grid with a
// 3-wide cyan marker column and a white description column inside a cyan-bordered
// Panel with (1,2) padding and a bold title.
func renderSelect(options []Option, promptText string, sel int) []string {
	w := width()
	inner := w - 2
	const padX = 2
	contentW := inner - 2*padX

	// Inner Table.grid rows. pad_edge=False with collapsed (0,2) padding means:
	// col0 is width 3 (left-justified marker), then a 2-space inter-column gap,
	// then col1. So each row begins with 5 columns before the description.
	content := make([]string, 0, len(options)+2)
	for i, o := range options {
		marker := " "
		if i == sel {
			marker = "▶"
		}
		col0 := "[cyan]" + marker + "[/cyan]  " // marker + 2 = width 3
		col1 := "[cyan]" + o.Key + "[/cyan] [dim](" + o.Label + ")[/dim]"
		content = append(content, col0+"  "+col1)
	}
	// table.add_row("", "") — blank spacer row.
	content = append(content, "")
	// table.add_row("", "[dim]Use ↑/↓ ...[/dim]") — 5-column indent, then hint.
	content = append(content, "     [dim]Use ↑/↓ to navigate, Enter to select, Esc to cancel[/dim]")

	// Panel padding=(1,2): one blank line above and below the content.
	body := make([]string, 0, len(content)+2)
	body = append(body, "")
	body = append(body, content...)
	body = append(body, "")

	lines := make([]string, 0, len(body)+2)
	lines = append(lines, topBorderCyan(promptText, inner))
	for _, ln := range body {
		right := contentW - displayWidth(ln)
		if right < 0 {
			right = 0
		}
		lines = append(lines,
			"[cyan]│[/cyan]"+strings.Repeat(" ", padX)+ln+
				strings.Repeat(" ", right+padX)+"[cyan]│[/cyan]")
	}
	lines = append(lines, "[cyan]╰"+strings.Repeat("─", inner)+"╯[/cyan]")
	return lines
}

// topBorderCyan renders the top border with a centered bold title and cyan rule,
// spanning inner+2 columns. Mirrors Panel(title="[bold]{prompt}[/bold]",
// border_style="cyan").
func topBorderCyan(title string, inner int) string {
	t := " " + title + " "
	tw := displayWidth(t)
	if tw > inner {
		return "[cyan]╭" + strings.Repeat("─", inner) + "╮[/cyan]"
	}
	left := (inner - tw) / 2
	right := inner - tw - left
	return "[cyan]╭" + strings.Repeat("─", left) + "[/cyan]" +
		"[bold]" + t + "[/bold]" +
		"[cyan]" + strings.Repeat("─", right) + "╮[/cyan]"
}

// printFreshPanel prints each panel line (markup applied) followed by a newline.
func printFreshPanel(lines []string) {
	var b strings.Builder
	for _, ln := range lines {
		b.WriteString(applyMarkup(ln))
		b.WriteByte('\n')
	}
	fmt.Fprint(os.Stdout, b.String())
}

// redrawPanel repaints the panel in place: it moves the cursor up over the
// previously printed lines and reprints each, clearing to end of line first.
func redrawPanel(lines []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "\x1b[%dA\r", len(lines))
	for _, ln := range lines {
		b.WriteString("\x1b[2K")
		b.WriteString(applyMarkup(ln))
		b.WriteByte('\n')
	}
	fmt.Fprint(os.Stdout, b.String())
}

// eraseRegion erases the n-line panel (transient exit): move up n lines and
// clear from the cursor to the end of the screen.
func eraseRegion(n int) {
	fmt.Fprintf(os.Stdout, "\x1b[%dA\r\x1b[0J", n)
}

// ---------------------------------------------------------------------------
// Raw-mode keypress reading (mirrors readchar.readkey + get_key)
// ---------------------------------------------------------------------------

// readAction reads a single logical keypress and maps it to an action string
// ("up", "down", "enter", "escape", or "other"). The second return value is true
// only for Ctrl-C, mirroring get_key raising KeyboardInterrupt.
func readAction(fd int) (string, bool) {
	b, err := readByteBlocking(fd)
	if err != nil { // EOF or read error — treat as cancellation.
		return "escape", false
	}
	switch b {
	case 0x1b: // ESC — arrow-key sequence or a bare Escape.
		setReadTimeout(fd, true)
		b2, ok := readByteTimeout(fd)
		if !ok { // no continuation → bare Escape.
			setReadTimeout(fd, false)
			return "escape", false
		}
		if b2 == '[' || b2 == 'O' {
			b3, ok3 := readByteTimeout(fd)
			setReadTimeout(fd, false)
			if ok3 {
				switch b3 {
				case 'A':
					return "up", false
				case 'B':
					return "down", false
				}
			}
			return "other", false
		}
		setReadTimeout(fd, false)
		return "other", false
	case 0x10: // Ctrl-P
		return "up", false
	case 0x0e: // Ctrl-N
		return "down", false
	case 0x0d, 0x0a: // CR / LF (Enter; ICRNL maps CR→LF)
		return "enter", false
	case 0x03: // Ctrl-C
		return "", true
	}
	return "other", false
}

// enterRaw switches the terminal to a raw-ish mode suitable for single-keypress
// reads: echo, canonical mode, signal generation, and extended input processing
// are disabled, and VMIN/VTIME are set for a blocking one-byte read. Input and
// output flags are left untouched (OPOST stays on, so newlines still render as
// CR/LF; ISIG off means Ctrl-C arrives as byte 0x03). It returns a restore
// function and whether raw mode was successfully entered.
func enterRaw(fd int) (func(), bool) {
	old, err := getTermios(fd)
	if err != nil {
		return nil, false
	}
	// syscall.Read below bypasses the runtime poller; ensure the fd blocks.
	_ = syscall.SetNonblock(fd, false)

	raw := old
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := setTermios(fd, &raw); err != nil {
		_ = syscall.SetNonblock(fd, true)
		return nil, false
	}
	return func() {
		setTermios(fd, &old)
		_ = syscall.SetNonblock(fd, true)
	}, true
}

// setReadTimeout toggles between the blocking one-byte read mode (VMIN=1,
// VTIME=0) and a short-timeout poll (VMIN=0, VTIME=1 ≈ 0.1s) used to detect
// whether an ESC byte is the start of an arrow-key sequence or a bare Escape.
func setReadTimeout(fd int, on bool) {
	t, err := getTermios(fd)
	if err != nil {
		return
	}
	if on {
		t.Cc[syscall.VMIN] = 0
		t.Cc[syscall.VTIME] = 1
	} else {
		t.Cc[syscall.VMIN] = 1
		t.Cc[syscall.VTIME] = 0
	}
	setTermios(fd, &t)
}

// readByteBlocking reads exactly one byte, retrying on EINTR.
func readByteBlocking(fd int) (byte, error) {
	var buf [1]byte
	for {
		n, err := syscall.Read(fd, buf[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.EOF
		}
		return buf[0], nil
	}
}

// readByteTimeout reads one byte under the VTIME timeout, returning ok=false when
// the timeout elapses with no input (VMIN=0, VTIME>0 → read returns 0 bytes).
func readByteTimeout(fd int) (byte, bool) {
	var buf [1]byte
	for {
		n, err := syscall.Read(fd, buf[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return 0, false
		}
		return buf[0], true
	}
}

// getTermios reads the terminal attributes for fd via ioctl.
func getTermios(fd int) (syscall.Termios, error) {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		uintptr(fd),
		uintptr(ioctlReadTermios),
		uintptr(unsafe.Pointer(&t)),
	)
	if errno != 0 {
		return t, errno
	}
	return t, nil
}

// setTermios writes the terminal attributes for fd via ioctl.
func setTermios(fd int, t *syscall.Termios) error {
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		uintptr(fd),
		uintptr(ioctlWriteTermios),
		uintptr(unsafe.Pointer(t)),
	)
	if errno != 0 {
		return errno
	}
	return nil
}
