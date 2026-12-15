//go:build unix

package server

import "syscall"

func syscallUmask(mask int) int { return syscall.Umask(mask) }
