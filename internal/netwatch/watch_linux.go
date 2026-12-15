//go:build linux

package netwatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// dump reads a whole table the way `ip` does, into st, saying nothing.
func dump(st *State, what int) error {
	b, err := syscall.NetlinkRIB(what, syscall.AF_UNSPEC)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(b)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		st.Apply(m, false)
	}
	return nil
}

// Read is the kernel's tables now: links, addresses, default routes and
// neighbours.
func Read() (*State, error) {
	st := NewState()
	for _, what := range []int{syscall.RTM_GETLINK, syscall.RTM_GETADDR, syscall.RTM_GETROUTE, syscall.RTM_GETNEIGH} {
		if err := dump(st, what); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func subscribe(proto int, groups uint32) (int, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, proto)
	if err != nil {
		return -1, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: groups}); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	/* A second at most in each read, so the loop sees its context end:
	 * closing a socket another thread is blocked reading does not wake
	 * it on Linux. */
	tv := syscall.Timeval{Sec: 1}
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	// Room for a burst: a bridge coming up announces a lot at once.
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1<<20)
	return fd, nil
}

/* Watch reports what changes until ctx ends. Subscribed first and read
 * whole second, so nothing that happens in between is missed; a message
 * about something already read is no change and says nothing. */
func Watch(ctx context.Context, fn func([]Change)) error {
	fd, err := subscribe(syscall.NETLINK_ROUTE,
		grpLink|grpNeigh|grpIPv4Addr|grpIPv4Route|grpIPv6Addr|grpIPv6Route)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	st, err := Read()
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<16)
	for ctx.Err() == nil {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			switch {
			case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EINTR):
				continue
			case errors.Is(err, syscall.ENOBUFS):
				/* The kernel dropped messages: read everything again and
				 * report the difference. */
				now, rerr := Read()
				if rerr != nil {
					return rerr
				}
				if cs := Diff(st, now); len(cs) > 0 {
					fn(cs)
				}
				st = now
				continue
			}
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			continue
		}
		var cs []Change
		routesStale := false
		for _, m := range msgs {
			got := st.Apply(m, true)
			for _, c := range got {
				if c.Kind == "link" || c.Kind == "address" {
					routesStale = true
				}
			}
			cs = append(cs, got...)
		}
		/* A route that goes with its address or its link is taken away
		 * without a word (IPv4 sends no RTM_DELROUTE for it): the default
		 * routes are read again whenever a link or an address changed. */
		if routesStale {
			cs = append(cs, st.rereadRoutes()...)
		}
		if len(cs) > 0 {
			fn(cs)
		}
	}
	return nil
}

func (s *State) rereadRoutes() []Change {
	now := &State{links: s.links, addrs: map[string]addrKey{}, defaults: map[string]routeKey{}, neigh: map[string]string{}}
	if err := dump(now, syscall.RTM_GETROUTE); err != nil {
		return nil
	}
	old := &State{links: s.links, addrs: map[string]addrKey{}, defaults: s.defaults, neigh: map[string]string{}}
	cs := Diff(old, now)
	s.defaults = now.defaults
	return cs
}

/* WatchConntrack calls fn each time the kernel reports connections opened
 * or closed (a batch at a time), until ctx ends. It needs CAP_NET_ADMIN,
 * which the net module keeps. */
func WatchConntrack(ctx context.Context, fn func(n int)) error {
	const (
		netlinkNetfilter = 12
		nfnlgrpNew       = 1
		nfnlgrpDestroy   = 3
	)
	fd, err := subscribe(netlinkNetfilter, 1<<(nfnlgrpNew-1)|1<<(nfnlgrpDestroy-1))
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	buf := make([]byte, 1<<16)
	for ctx.Err() == nil {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.ENOBUFS) {
				// Too many to hear each: something changed, which is all
				// the caller asks.
				fn(1)
				continue
			}
			return err
		}
		msgs, _ := syscall.ParseNetlinkMessage(buf[:n])
		if len(msgs) > 0 {
			fn(len(msgs))
		}
	}
	return nil
}

/* WatchFile calls fn when the file is written, replaced or removed --
 * dnsmasq's lease file -- by watching its directory, so a file replaced by
 * a rename is still followed. */
func WatchFile(ctx context.Context, path string, fn func()) error {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	dir, base := filepath.Dir(path), filepath.Base(path)
	if _, err := syscall.InotifyAddWatch(fd, dir,
		syscall.IN_CLOSE_WRITE|syscall.IN_MODIFY|syscall.IN_MOVED_TO|syscall.IN_CREATE|syscall.IN_DELETE); err != nil {
		return &os.PathError{Op: "inotify", Path: dir, Err: err}
	}
	/* Waited on with epoll, a second at a time, so the context is seen
	 * and nothing is read until there is something to read. */
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return err
	}
	defer syscall.Close(ep)
	if err := syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd,
		&syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}); err != nil {
		return err
	}
	evs := make([]syscall.EpollEvent, 1)
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		if k, err := syscall.EpollWait(ep, evs, 1000); err != nil || k == 0 {
			if err != nil && !errors.Is(err, syscall.EINTR) {
				return err
			}
			continue
		}
		n, err := syscall.Read(fd, buf)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		hit := false
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
			nameLen := int(ev.Len)
			name := ""
			if nameLen > 0 && off+syscall.SizeofInotifyEvent+nameLen <= n {
				name = cstr(buf[off+syscall.SizeofInotifyEvent : off+syscall.SizeofInotifyEvent+nameLen])
			}
			if name == base {
				hit = true
			}
			off += syscall.SizeofInotifyEvent + nameLen
		}
		if hit {
			fn()
		}
	}
	return nil
}
