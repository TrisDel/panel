//go:build linux

package fleet

import (
	"context"
	"net"
	"sync"
	"syscall"
	"time"
)

/* The socket: one, on 0.0.0.0:5353, shared with anything else speaking
 * mDNS on the machine (SO_REUSEPORT), in the group on each interface
 * spoken on. Which interface a packet came in on is asked of the kernel
 * (IP_PKTINFO): the group is joined per interface, but a packet for it is
 * delivered whichever interface it arrived on. */
type udpSocket struct {
	conn   *net.UDPConn
	fd     int
	mu     sync.Mutex // IP_MULTICAST_IF and the write that uses it
	jmu    sync.Mutex
	ifaces map[int]net.Interface
	stop   context.CancelFunc
}

func listen(ctx context.Context, m *MDNS) (*udpSocket, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
			if serr == nil {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, 0xf /* SO_REUSEPORT */, 1)
			}
		})
		return serr
	}}
	pc, err := lc.ListenPacket(ctx, "udp4", net.JoinHostPort("0.0.0.0", itoa(m.group.Port)))
	if err != nil {
		return nil, err
	}
	conn := pc.(*net.UDPConn)
	s := &udpSocket{conn: conn, ifaces: map[int]net.Interface{}}
	raw, _ := conn.SyscallConn()
	raw.Control(func(fd uintptr) {
		s.fd = int(fd)
		syscall.SetsockoptInt(s.fd, syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)
		syscall.SetsockoptInt(s.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		syscall.SetsockoptInt(s.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
	})
	rctx, cancel := context.WithCancel(ctx)
	s.stop = cancel
	s.rejoin(m)
	go s.read(rctx, m)
	go func() {
		/* Interfaces come and go -- a USB adapter, a bridge made by
		 * switching Router on. Looked at twice a minute: a list in the
		 * kernel, not a question on the network. */
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
				if s.rejoin(m) {
					m.announce(false)
				}
			}
		}
	}()
	return s, nil
}

// rejoin joins the group on each interface allowed now and leaves the
// others. It says whether any was newly joined.
func (s *udpSocket) rejoin(m *MDNS) bool {
	all, err := net.Interfaces()
	if err != nil {
		return false
	}
	grp := [4]byte{224, 0, 0, 251}
	s.jmu.Lock()
	defer s.jmu.Unlock()
	now := map[int]net.Interface{}
	added := false
	for _, ifc := range all {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagMulticast == 0 || ifc.Flags&net.FlagLoopback != 0 || !m.allow(ifc) {
			continue
		}
		now[ifc.Index] = ifc
		if _, ok := s.ifaces[ifc.Index]; !ok {
			if err := syscall.SetsockoptIPMreqn(s.fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP,
				&syscall.IPMreqn{Multiaddr: grp, Ifindex: int32(ifc.Index)}); err == nil || err == syscall.EADDRINUSE {
				added = true
			} else {
				delete(now, ifc.Index)
			}
		}
	}
	for idx := range s.ifaces {
		if _, ok := now[idx]; !ok {
			syscall.SetsockoptIPMreqn(s.fd, syscall.IPPROTO_IP, syscall.IP_DROP_MEMBERSHIP,
				&syscall.IPMreqn{Multiaddr: grp, Ifindex: int32(idx)})
		}
	}
	s.ifaces = now
	return added
}

func (s *udpSocket) joined() []net.Interface {
	s.jmu.Lock()
	defer s.jmu.Unlock()
	out := make([]net.Interface, 0, len(s.ifaces))
	for _, i := range s.ifaces {
		out = append(out, i)
	}
	return out
}

func (s *udpSocket) send(b []byte, dst *net.UDPAddr, ifindex int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dst.IP.IsMulticast() {
		if err := syscall.SetsockoptIPMreqn(s.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF,
			&syscall.IPMreqn{Ifindex: int32(ifindex)}); err != nil {
			return err
		}
	}
	_, err := s.conn.WriteToUDP(b, dst)
	return err
}

func (s *udpSocket) read(ctx context.Context, m *MDNS) {
	buf := make([]byte, 9000)
	oob := make([]byte, 256)
	for ctx.Err() == nil {
		s.conn.SetReadDeadline(time.Now().Add(time.Second))
		n, oobn, _, from, err := s.conn.ReadMsgUDP(buf, oob)
		if err != nil {
			continue
		}
		ifindex := 0
		if cms, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, cm := range cms {
				if cm.Header.Level == syscall.IPPROTO_IP && cm.Header.Type == syscall.IP_PKTINFO && len(cm.Data) >= syscall.SizeofInet4Pktinfo {
					info := (*syscall.Inet4Pktinfo)(unsafePointer(&cm.Data[0]))
					ifindex = int(info.Ifindex)
				}
			}
		}
		s.jmu.Lock()
		ifc, ok := s.ifaces[ifindex]
		s.jmu.Unlock()
		if !ok {
			// Not an interface spoken on: the uplink, a tunnel.
			continue
		}
		m.handle(append([]byte(nil), buf[:n]...), from, &ifc)
	}
}

func (s *udpSocket) close() {
	s.stop()
	s.conn.Close()
}
