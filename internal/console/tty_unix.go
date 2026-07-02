//go:build darwin || linux

package console

import (
	"os"
	"syscall"
	"unsafe"
)

// terminalWidth returns the stdout terminal width in columns, or 0 if it
// cannot be determined (caller falls back to the 80-column default).
func terminalWidth() int {
	type winsize struct {
		Row, Col, Xpixel, Ypixel uint16
	}
	ws := &winsize{}
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		os.Stdout.Fd(),
		uintptr(syscall.TIOCGWINSZ),
		uintptr(unsafe.Pointer(ws)),
	)
	if errno != 0 || ws.Col == 0 {
		return 0
	}
	return int(ws.Col)
}
