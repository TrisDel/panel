//go:build linux

package mdnsrelay

import (
	"context"
	"log"
	"net"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Sides is which interface is home and which the Isolated network: "" when there is none.
type Sides func(ctx context.Context) (home, isolated string)

/* Run relays until ctx ends. sides is asked every half minute, and the
 * relay sits idle while either is "". Its own socket on 0.0.0.0:5353,
 * shared (SO_REUSEPORT) with whatever else speaks mDNS here; in the group
 * on both sides only; its own packets not heard back (loop off); and what
 * comes from one of this machine's own addresses never relayed -- the
 * panel's own questions stay at home. At most perSecond packets a second
 * each way. */
func Run(ctx context.Context, sides Sides, logger *log.Logger) {
	var r *relay
	defer func() {
		if r != nil {
			r.close()
		}
	}()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		home, iso := sides(ctx)
		hi, ii := ifaceByName(home), ifaceByName(iso)
		switch {
		case hi == nil || ii == nil:
			if r != nil {
				logger.Printf("casting relay: stopped")
				r.close()
				r = nil
			}
		case r == nil || r.home != hi.Index || r.iso != ii.Index:
			if r != nil {
				r.close()
			}
			var err error
			r, err = open(ctx, hi.Index, ii.Index)
			if err != nil {
				logger.Printf("casting relay: %v", err)
				r = nil
			} else {
				logger.Printf("casting relay: between %s and %s", home, iso)
			}
		}
		if r != nil {
			r.ownAddrs()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func ifaceByName(name string) *net.Interface {
	if name == "" {
		return nil
	}
	i, err := net.InterfaceByName(name)
	if err != nil || i.Flags&net.FlagUp == 0 {
		return nil
	}
	return i
}

const perSecond = 50

type relay struct {
	conn      *net.UDPConn
	fd        int
	home, iso int
	mu        sync.Mutex
	own       map[string]bool
	stop      context.CancelFunc
}

func open(ctx context.Context, home, iso int) (*relay, error) {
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
	pc, err := lc.ListenPacket(ctx, "udp4", "0.0.0.0:5353")
	if err != nil {
		return nil, err
	}
	conn := pc.(*net.UDPConn)
	r := &relay{conn: conn, home: home, iso: iso, own: map[string]bool{}}
	raw, _ := conn.SyscallConn()
	var jerr error
	raw.Control(func(fd uintptr) {
		r.fd = int(fd)
		syscall.SetsockoptInt(r.fd, syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)
		syscall.SetsockoptInt(r.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		syscall.SetsockoptInt(r.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 0)
		for _, idx := range []int{home, iso} {
			err := syscall.SetsockoptIPMreqn(r.fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP,
				&syscall.IPMreqn{Multiaddr: [4]byte{224, 0, 0, 251}, Ifindex: int32(idx)})
			if err != nil && err != syscall.EADDRINUSE {
				jerr = err
			}
		}
	})
	if jerr != nil {
		conn.Close()
		return nil, jerr
	}
	r.ownAddrs()
	rctx, cancel := context.WithCancel(ctx)
	r.stop = cancel
	go r.read(rctx)
	return r, nil
}

func (r *relay) ownAddrs() {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return
	}
	own := map[string]bool{}
	for _, a := range addrs {
		if ip, _, err := net.ParseCIDR(a.String()); err == nil {
			own[ip.String()] = true
		}
	}
	r.mu.Lock()
	r.own = own
	r.mu.Unlock()
}

func (r *relay) read(ctx context.Context) {
	buf := make([]byte, MaxPacket+1)
	oob := make([]byte, 256)
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	var second int64
	sent := map[Way]int{}
	for ctx.Err() == nil {
		r.conn.SetReadDeadline(time.Now().Add(time.Second))
		n, oobn, _, from, err := r.conn.ReadMsgUDP(buf, oob)
		if err != nil {
			continue
		}
		ifindex := 0
		if cms, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, cm := range cms {
				if cm.Header.Level == syscall.IPPROTO_IP && cm.Header.Type == syscall.IP_PKTINFO && len(cm.Data) >= syscall.SizeofInet4Pktinfo {
					ifindex = int((*syscall.Inet4Pktinfo)(unsafe.Pointer(&cm.Data[0])).Ifindex)
				}
			}
		}
		if ifindex != r.home && ifindex != r.iso {
			continue
		}
		r.mu.Lock()
		mine := r.own[from.IP.String()]
		r.mu.Unlock()
		if mine {
			continue
		}
		out, way := Relay(buf[:n], ifindex == r.home)
		if way == Drop {
			continue
		}
		if now := time.Now().Unix(); now != second {
			second, sent = now, map[Way]int{}
		}
		if sent[way] >= perSecond {
			continue
		}
		sent[way]++
		to := r.iso
		if way == ToHome {
			to = r.home
		}
		if err := syscall.SetsockoptIPMreqn(r.fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF,
			&syscall.IPMreqn{Ifindex: int32(to)}); err != nil {
			continue
		}
		r.conn.WriteToUDP(out, group)
	}
}

func (r *relay) close() {
	r.stop()
	r.conn.Close()
}
