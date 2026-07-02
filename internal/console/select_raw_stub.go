//go:build !darwin && !linux

package console

import "io"

// Raw-mode console input is only implemented for Unix (see select_raw_unix.go).
// On other platforms (e.g. Windows) enterRaw reports failure, so
// SelectWithArrows takes the line-input fallback and never calls the byte
// readers below. They exist solely so the package compiles everywhere.

func enterRaw(fd int) (func(), bool) { return nil, false }

func setReadTimeout(fd int, on bool) {}

func readByteBlocking(fd int) (byte, error) { return 0, io.EOF }

func readByteTimeout(fd int) (byte, bool) { return 0, false }
