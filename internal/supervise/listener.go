// Package supervise runs the panel's processes.
//
// The master is the only component that is root, so it is the only one that
// can create a socket with exactly the right owner and mode. It does that up
// front and hands each child the listener already open. A child therefore
// needs no write access to the directory its socket lives in, which removes
// the whole class of first-install failures where an account could reach a
// directory but not create anything in it.
package supervise

import (
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// Listener describes a socket the master creates on a child's behalf.
type Listener struct {
	// Name is how the child asks for it; see internal/inherit.
	Name string
	// Net is "tcp" or "unix".
	Net  string
	Addr string

	// Owner, Group and Mode apply to unix sockets only.
	Owner string
	Group string
	Mode  os.FileMode

	ln   net.Listener
	file *os.File
}

// Open binds the socket and prepares the descriptor to be passed on.
func (l *Listener) Open() error {
	if l.ln != nil {
		return nil
	}
	switch l.Net {
	case "tcp":
		ln, err := net.Listen("tcp", l.Addr)
		if err != nil {
			return fmt.Errorf("listen tcp %s: %w", l.Addr, err)
		}
		l.ln = ln

	case "unix":
		if err := os.MkdirAll(filepath.Dir(l.Addr), 0o750); err != nil {
			return err
		}
		// A stale socket from an unclean shutdown would otherwise make this
		// look like the address is in use.
		if err := os.Remove(l.Addr); err != nil && !os.IsNotExist(err) {
			return err
		}
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.Addr, Net: "unix"})
		if err != nil {
			return fmt.Errorf("listen unix %s: %w", l.Addr, err)
		}
		// Go removes the socket path when the listener is closed. The master
		// keeps its copy open for the life of the process so it can hand the
		// same listener to a replacement child, and closing it at shutdown
		// must not pull the path out from under a child still serving on it.
		ln.SetUnlinkOnClose(false)
		l.ln = ln

		if err := l.applyOwnership(); err != nil {
			ln.Close()
			os.Remove(l.Addr)
			l.ln = nil
			return err
		}

	default:
		return fmt.Errorf("supervise: unknown network %q", l.Net)
	}

	f, err := l.ln.(interface{ File() (*os.File, error) }).File()
	if err != nil {
		l.ln.Close()
		l.ln = nil
		return fmt.Errorf("supervise: %s: %w", l.Name, err)
	}
	l.file = f
	return nil
}

func (l *Listener) applyOwnership() error {
	uid, gid := -1, -1
	if l.Owner != "" {
		u, err := user.Lookup(l.Owner)
		if err != nil {
			return fmt.Errorf("socket owner %q: %w", l.Owner, err)
		}
		uid, _ = strconv.Atoi(u.Uid)
	}
	if l.Group != "" {
		g, err := user.LookupGroup(l.Group)
		if err != nil {
			return fmt.Errorf("socket group %q: %w", l.Group, err)
		}
		gid, _ = strconv.Atoi(g.Gid)
	}
	if uid >= 0 || gid >= 0 {
		if err := os.Chown(l.Addr, uid, gid); err != nil {
			return fmt.Errorf("chown %s: %w", l.Addr, err)
		}
	}
	mode := l.Mode
	if mode == 0 {
		mode = 0o660
	}
	if err := os.Chmod(l.Addr, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", l.Addr, err)
	}
	return nil
}

// File is the descriptor handed to a child.
func (l *Listener) File() *os.File { return l.file }

// Close releases the listener. It deliberately does not remove the socket path.
//
// It used to, and that was a race with restarting. "rcctl restart" signals the
// old master and starts the new one without waiting for the old to finish
// exiting, so the sequence is: new master binds /var/run/panel/broker.sock,
// old master's cleanup runs, and the path the new one is serving on is
// unlinked by a process on its way out.
//
// What that leaves is the hardest kind of broken to read: every process up and
// listening, nothing in any log, and every socket path missing -- so the panel
// reports "broker unreachable: no such file or directory" about a broker that
// is running perfectly well. It survived a boot and was cured by restarting
// again, which is exactly the shape of a race and exactly what was reported.
//
// Nothing is lost by leaving the path. Open() already removes a stale socket
// before binding, which is where a leftover would matter, and /var/run is
// cleared at boot. Removing a path this process may no longer own can only do
// harm; leaving one can only leave a file.
func (l *Listener) Close() {
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
	if l.ln != nil {
		l.ln.Close()
		l.ln = nil
	}
}
