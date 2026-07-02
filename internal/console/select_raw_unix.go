//go:build darwin || linux

package console

import (
	"io"
	"syscall"
	"unsafe"
)

// This file holds the Unix (termios/ioctl) raw-mode primitives used by the
// interactive arrow-key selector in select.go. The ioctl request numbers come
// from select_darwin.go / select_linux.go. On non-Unix platforms these are
// replaced by the stubs in select_raw_stub.go, and SelectWithArrows falls back
// to line input.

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
