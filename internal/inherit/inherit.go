// Package inherit is the convention by which panel-masterd hands already-bound
// sockets to its children.
//
// The master runs as root, so it can create a listening socket anywhere with
// exactly the right owner and mode. The child receives it already open and
// never needs write permission on the directory it lives in. That removes the
// entire class of first-install failures where a module account could traverse
// a directory but not create a socket in it.
//
// Descriptors arrive starting at 3, in the order named by PANEL_LISTEN_FDS.
package inherit

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// EnvNames carries the ordered, comma-separated names of the inherited
// descriptors. Its presence is also how a child knows it was started by the
// master rather than by hand.
const EnvNames = "PANEL_LISTEN_FDS"

// FirstFD is where os/exec places the first entry of ExtraFiles.
const FirstFD = 3

// Names returns the logical names of the inherited descriptors, in order.
func Names() []string {
	raw := os.Getenv(EnvNames)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

// Supervised reports whether this process was started by the master.
func Supervised() bool { return os.Getenv(EnvNames) != "" }

// Has reports whether a descriptor with this name was passed.
func Has(name string) bool {
	for _, n := range Names() {
		if n == name {
			return true
		}
	}
	return false
}

// Listener returns the inherited listener with the given name.
func Listener(name string) (net.Listener, error) {
	for i, n := range Names() {
		if n == name {
			return ListenerAt(FirstFD+i, name)
		}
	}
	return nil, fmt.Errorf("inherit: no descriptor named %q was passed (got %v)", name, Names())
}

// All adopts every inherited listener, in the order they were passed.
//
// A child is given exactly the sockets it needs, so taking all of them is the
// right thing for a process with more than one, such as the API tier when it
// is configured to listen on several addresses.
func All() ([]net.Listener, error) {
	names := Names()
	out := make([]net.Listener, 0, len(names))
	for i, n := range names {
		ln, err := ListenerAt(FirstFD+i, n)
		if err != nil {
			for _, prev := range out {
				prev.Close()
			}
			return nil, err
		}
		out = append(out, ln)
	}
	return out, nil
}

// ListenerAt adopts a specific descriptor as a listener.
func ListenerAt(fd int, name string) (net.Listener, error) {
	f := os.NewFile(uintptr(fd), "listener:"+name)
	if f == nil {
		return nil, fmt.Errorf("inherit: descriptor %d is not open", fd)
	}
	// FileListener dups the descriptor, so the original can be closed. Leaving
	// it open would keep the socket alive after the listener is shut down.
	ln, err := net.FileListener(f)
	closeErr := f.Close()
	if err != nil {
		return nil, fmt.Errorf("inherit: descriptor %d (%s) is not a listening socket: %w", fd, name, err)
	}
	if closeErr != nil {
		ln.Close()
		return nil, closeErr
	}
	return ln, nil
}

// Env builds the environment entry a parent sets for the descriptors it passes.
func Env(names []string) string {
	return EnvNames + "=" + strings.Join(names, ",")
}

/* Conn returns the inherited connected socket with the given name: one end
 * of a socketpair the master made for this child alone (1.103.0, the
 * broker's line to the master for who is calling). */
func Conn(name string) (*net.UnixConn, error) {
	for i, n := range Names() {
		if n != name {
			continue
		}
		f := os.NewFile(uintptr(FirstFD+i), "conn:"+name)
		if f == nil {
			return nil, fmt.Errorf("inherit: descriptor %d is not open", FirstFD+i)
		}
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("inherit: descriptor %d (%s) is not a socket: %w", FirstFD+i, name, err)
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			c.Close()
			return nil, fmt.Errorf("inherit: descriptor %d (%s) is not a unix socket", FirstFD+i, name)
		}
		return uc, nil
	}
	return nil, fmt.Errorf("inherit: no descriptor named %q was passed (got %v)", name, Names())
}
