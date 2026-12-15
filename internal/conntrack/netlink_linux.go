package conntrack

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"syscall"
	"time"
)

/* dumpTable asks the kernel for every tracked connection over ctnetlink
 * and returns each one's source. It needs CAP_NET_ADMIN, which the net
 * module, running as root, has. */
func dumpTable() ([]string, error) {
	var out []string
	err := dumpEach(func(data []byte) { out = append(out, sourceOf(data)) })
	return out, err
}

/* countTable is how many tracked connections each source has, counted as
 * the dump is read: nothing is kept per connection (1.188.0). */
func countTable() (map[netip.Addr]int, error) {
	out := map[netip.Addr]int{}
	err := dumpEach(func(data []byte) {
		if a, ok := sourceAddrOf(data); ok {
			out[a]++
		}
	})
	return out, err
}

// dumpFlowsTable is every tracked connection, whole (1.156.0).
func dumpFlowsTable() ([]Flow, error) {
	var out []Flow
	err := dumpEach(func(data []byte) {
		if f, ok := flowOf(data); ok {
			out = append(out, f)
		}
	})
	return out, err
}

// dumpEach dumps the table, calling fn with each connection's message (nfgenmsg first).
func dumpEach(fn func(data []byte)) error {
	const (
		netlinkNetfilter = 12
		nfnlSubsysCT     = 1 // NFNL_SUBSYS_CTNETLINK
		ctGet            = 1 // IPCTNL_MSG_CT_GET
	)
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, netlinkNetfilter)
	if err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	defer syscall.Close(fd)
	// A dump that stalls is not waited on for ever: the page asks again.
	tv := syscall.NsecToTimeval(int64(5 * time.Second))
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	// nlmsghdr (16) + nfgenmsg (4): family AF_UNSPEC, so IPv4 and IPv6 both.
	req := make([]byte, 20)
	binary.NativeEndian.PutUint32(req[0:4], 20)
	binary.NativeEndian.PutUint16(req[4:6], nfnlSubsysCT<<8|ctGet)
	binary.NativeEndian.PutUint16(req[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_DUMP)
	binary.NativeEndian.PutUint32(req[8:12], 1)
	if err := syscall.Sendto(fd, req, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	buf := make([]byte, 1<<16)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			return fmt.Errorf("netlink: %w", err)
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return fmt.Errorf("netlink: %w", err)
		}
		for _, m := range msgs {
			switch m.Header.Type {
			case syscall.NLMSG_DONE:
				return nil
			case syscall.NLMSG_ERROR:
				if len(m.Data) >= 4 {
					if e := int32(binary.NativeEndian.Uint32(m.Data[0:4])); e != 0 {
						return fmt.Errorf("netlink: %w", syscall.Errno(-e))
					}
				}
				return nil
			default:
				fn(m.Data)
			}
		}
	}
}
