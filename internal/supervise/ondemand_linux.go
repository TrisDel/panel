//go:build linux

package supervise

import (
	"context"
	"os"
	"syscall"
	"unsafe"
)

/* waitReadable waits until a listener has a connection waiting, or ctx
 * ends. select(2) with a short timeout, so a stop is noticed: nothing here
 * accepts -- the child started for it does. */
func waitReadable(ctx context.Context, f *os.File) bool {
	/* Not f.Fd(), which would put the descriptor -- shared with the
	 * child's copy -- into blocking mode. */
	fd := -1
	if rc, err := f.SyscallConn(); err == nil {
		rc.Control(func(p uintptr) { fd = int(p) })
	}
	if fd < 0 || fd >= len(syscall.FdSet{}.Bits)*int(unsafe.Sizeof(syscall.FdSet{}.Bits[0]))*8 {
		// Cannot be waited on this way: started at once, as any child is.
		return ctx.Err() == nil
	}
	for ctx.Err() == nil {
		/* Bits is [16]int64 on 64-bit and [32]int32 on 32-bit ARM
		 * (review, 1.104.0): the word size is read, not assumed. */
		var set syscall.FdSet
		w := int(unsafe.Sizeof(set.Bits[0])) * 8
		set.Bits[fd/w] |= 1 << (uint(fd) % uint(w))
		tv := syscall.Timeval{Usec: 250000}
		n, err := syscall.Select(fd+1, &set, nil, nil, &tv)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if n > 0 {
			return ctx.Err() == nil
		}
	}
	return false
}
