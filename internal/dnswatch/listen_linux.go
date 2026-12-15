//go:build linux

package dnswatch

import (
	"context"
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
)

/* Listen reads DNS answers into names until ctx ends: a packet socket on
 * every interface (ETH_P_ALL), SOCK_DGRAM so the packet starts at its IP
 * header, the Filter attached before the first read. It needs
 * CAP_NET_RAW, which the net module is handed for this (decision 265).
 * The error is why it could not start; once reading, a bad packet is
 * skipped, never fatal. */
func Listen(ctx context.Context, names *Names) error {
	const ethPAll = 0x0003
	proto := int(htons(ethPAll))
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, proto)
	if err != nil {
		return fmt.Errorf("packet socket: %w", err)
	}
	prog := make([]syscall.SockFilter, len(Filter))
	for i, in := range Filter {
		prog[i] = syscall.SockFilter{Code: in.Code, Jt: in.Jt, Jf: in.Jf, K: in.K}
	}
	if err := syscall.AttachLsf(fd, prog); err != nil {
		syscall.Close(fd)
		return fmt.Errorf("packet filter: %w", err)
	}
	// Woken each second to notice ctx, rather than blocked for ever.
	tv := syscall.NsecToTimeval(int64(time.Second))
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	go func() { <-ctx.Done(); syscall.Close(fd) }()
	buf := make([]byte, 65536)
	for ctx.Err() == nil {
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EINTR {
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("packet socket: %w", err)
		}
		ll, ok := from.(*syscall.SockaddrLinklayer)
		if !ok {
			continue
		}
		v6 := htons(ll.Protocol) == 0x86dd
		dns, _, ok := Payload(buf[:n], v6)
		if !ok {
			continue
		}
		if name, addrs, ok := Answer(dns); ok {
			names.Add(name, addrs, time.Now())
		}
	}
	return nil
}

/* htons is a 16-bit value as the kernel holds it in network order, read
 * as a native integer -- the form a packet socket's protocol takes, both
 * ways. Its own inverse. */
func htons(v uint16) uint16 {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	return binary.NativeEndian.Uint16(b)
}
