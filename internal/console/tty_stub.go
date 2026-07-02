//go:build !darwin && !linux

package console

// terminalWidth returns 0 on platforms without a Unix ioctl-based width query
// (e.g. Windows), so width() falls back to the fixed 80-column default Rich
// uses for non-TTY output. Layout stays correct; it just won't expand to a
// wider terminal on those platforms.
func terminalWidth() int { return 0 }
