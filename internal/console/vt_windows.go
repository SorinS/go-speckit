//go:build windows

package console

import (
	"os"
	"syscall"
	"unsafe"
)

// On Windows, ANSI/VT escape sequences are only interpreted when the console
// has ENABLE_VIRTUAL_TERMINAL_PROCESSING set on its output mode. Modern hosts
// (Windows Terminal, the VS Code terminal, Windows 10 1511+) enable it, but the
// legacy conhost does not by default — without this, the Rich-style colored
// output emitted by applyMarkup would leak raw escape codes into the terminal.
//
// This mirrors what Python's Rich does when it constructs a Console on Windows.
// It runs once at package init and is best-effort: if the handle is not a
// console (output redirected to a file or pipe) or the OS build predates VT
// support, the mode is left untouched — and applyMarkup already strips styling
// whenever stdout is not a TTY, so redirected output stays clean either way.

const enableVirtualTerminalProcessing = 0x0004

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode = kernel32.NewProc("SetConsoleMode")
)

func init() {
	enableVirtualTerminal(os.Stdout.Fd())
	enableVirtualTerminal(os.Stderr.Fd())
}

// enableVirtualTerminal turns on ENABLE_VIRTUAL_TERMINAL_PROCESSING for the
// console handle backing fd, if it is a console and the flag isn't already set.
func enableVirtualTerminal(fd uintptr) {
	handle := syscall.Handle(fd)
	var mode uint32
	// GetConsoleMode returns 0 (false) when the handle is not a console — e.g.
	// output is redirected — in which case there is nothing to enable.
	r, _, _ := procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&mode)))
	if r == 0 {
		return
	}
	if mode&enableVirtualTerminalProcessing != 0 {
		return // already enabled by the host
	}
	procSetConsoleMode.Call(uintptr(handle), uintptr(mode|enableVirtualTerminalProcessing))
}
