//go:build darwin

package console

import "syscall"

// ioctl request numbers for reading/writing the terminal attributes on Darwin.
// (Linux uses TCGETS/TCSETS; see select_linux.go.) The VMIN/VTIME control-char
// indices and the termios flag bits are portable across both, so all raw-mode
// logic lives in select.go and only these two constants are platform-specific.
const (
	ioctlReadTermios  = syscall.TIOCGETA
	ioctlWriteTermios = syscall.TIOCSETA
)
