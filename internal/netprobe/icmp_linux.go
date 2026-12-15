//go:build linux

package netprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"syscall"
	"time"
)

/* ICMP is the echo on Linux: an unprivileged ICMP socket where the
 * kernel allows one (net.ipv4.ping_group_range), else a raw one, which
 * the net module -- root -- may open. IPv4 only. */
type ICMP struct{}

func (ICMP) Ping(ctx context.Context, addr string) (time.Duration, error) {
	ip := net.ParseIP(addr).To4()
	if ip == nil {
		return 0, fmt.Errorf("%q is not an IPv4 address", addr)
	}
	raw := false
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP)
	if err != nil {
		raw = true
		fd, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP)
	}
	if err != nil {
		// Said with its cause (1.145.1): "operation not permitted" alone sent the operator looking for a missing package.
		return 0, fmt.Errorf("%w: net.ipv4.ping_group_range leaves out group %d, and a raw socket needs CAP_NET_RAW (%v)",
			ErrUnavailable, syscall.Getgid(), err)
	}
	defer syscall.Close(fd)
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2 * time.Second)
	}
	id := uint16(rand.Intn(1 << 16))
	seq := uint16(rand.Intn(1 << 16))
	pkt := make([]byte, 16)
	pkt[0] = 8 // echo request
	binary.BigEndian.PutUint16(pkt[4:], id)
	binary.BigEndian.PutUint16(pkt[6:], seq)
	copy(pkt[8:], "panelpin")
	binary.BigEndian.PutUint16(pkt[2:], checksum(pkt))
	to := &syscall.SockaddrInet4{}
	copy(to.Addr[:], ip)
	start := time.Now()
	if err := syscall.Sendto(fd, pkt, 0, to); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			return 0, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return 0, err // no route: a lost echo
	}
	buf := make([]byte, 1500)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return 0, errors.New("no answer")
		}
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				continue
			}
			return 0, err
		}
		msg := buf[:n]
		if raw {
			if n < 20 {
				continue
			}
			msg = msg[int(msg[0]&0x0f)*4:]
		}
		f, isV4 := from.(*syscall.SockaddrInet4)
		if len(msg) < 8 || msg[0] != 0 || !isV4 || !net.IP(f.Addr[:]).Equal(ip) {
			continue
		}
		// A raw socket sees every echo answer on the machine: ours by id and sequence; the kernel matches a datagram one's.
		if binary.BigEndian.Uint16(msg[6:]) != seq || (raw && binary.BigEndian.Uint16(msg[4:]) != id) {
			continue
		}
		return time.Since(start), nil
	}
}

func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}
