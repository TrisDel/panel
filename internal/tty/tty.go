// Package tty turns terminal echo off while a password is typed.
//
// This exists instead of golang.org/x/term so the tree keeps its promise of a
// single third-party dependency.
//
// It calls tcgetattr(3), tcsetattr(3) and isatty(3) rather than pushing ioctl
// requests through syscall.Syscall. The generic syscall entry point is a libc
// shim on OpenBSD and is not somewhere to be clever; the POSIX functions are
// identical on every platform this runs on.
package tty

/*
#include <termios.h>   // tcgetattr(3), tcsetattr(3), ECHO, TCSAFLUSH
#include <unistd.h>    // isatty(3)
*/
import "C"

import (
	"errors"
	"os"
)

// ErrNotTerminal means stdin is a pipe, a file, or something else that cannot
// have its echo suppressed.
var ErrNotTerminal = errors.New("tty: standard input is not a terminal")

// IsTerminal reports whether f is attached to a terminal.
func IsTerminal(f *os.File) bool {
	return C.isatty(C.int(f.Fd())) == 1
}

// ReadPassword reads a line from f with echo disabled, restoring the previous
// terminal state before it returns, including on error and on a signal that
// unwinds through it.
func ReadPassword(f *os.File) ([]byte, error) {
	fd := C.int(f.Fd())

	var before C.struct_termios
	if C.tcgetattr(fd, &before) != 0 {
		return nil, ErrNotTerminal
	}

	quiet := before
	quiet.c_lflag &^= C.tcflag_t(C.ECHO)
	if C.tcsetattr(fd, C.TCSAFLUSH, &quiet) != 0 {
		return nil, errors.New("tty: could not disable echo")
	}
	defer C.tcsetattr(fd, C.TCSAFLUSH, &before)

	var (
		out []byte
		buf [1]byte
	)
	for {
		n, err := f.Read(buf[:])
		if n == 0 || err != nil {
			if len(out) == 0 && err != nil {
				return nil, err
			}
			return out, nil
		}
		switch buf[0] {
		case '\n', '\r':
			return out, nil
		case 0x7f, 0x08: // backspace
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, buf[0])
		}
		if len(out) > 1024 {
			return nil, errors.New("tty: password is implausibly long")
		}
	}
}
