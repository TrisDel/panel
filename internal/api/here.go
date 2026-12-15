package api

/* Where this machine is at home (1.175.0, decision 331): its own name and
 * its addresses on the home network, for what is reached there and not
 * through the relay -- the NAS's shares above all.
 *
 * The NAS page made its share addresses from the name the page was opened
 * by. Through the relay that is the relay's name, which carries the
 * panel's web pages and nothing else, so smb://panel-pi.example.org was
 * refused ("Connection refused") -- as it should be: shares are not put on
 * the internet. Now the page asks this machine where it is.
 *
 * The addresses: IPv4, on interfaces that are up, not the loopback, a
 * tunnel or a container's; on a router only its LAN side, when known. A
 * link-local address only when there is nothing else (the live stick on
 * a network with no DHCP). */

import (
	"net"
	"net/http"
	"os"
	"sort"
	"strings"

	"panel/internal/httpx"
)

// ifaceAddrs is an interface and its addresses, as read (a var for tests).
type ifaceAddrs struct {
	Name  string
	Up    bool
	Loop  bool
	Addrs []net.IP
}

var readIfaces = func() []ifaceAddrs {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []ifaceAddrs
	for _, ifc := range ifs {
		ia := ifaceAddrs{Name: ifc.Name, Up: ifc.Flags&net.FlagUp != 0, Loop: ifc.Flags&net.FlagLoopback != 0}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				ia.Addrs = append(ia.Addrs, n.IP)
			}
		}
		out = append(out, ia)
	}
	return out
}

var readHostname = os.Hostname

// notHome is an interface that is not the home network's: a tunnel, a container's.
func notHome(name string) bool {
	for _, p := range []string{"wg", "tun", "tap", "veth", "podman", "cni", "docker", "virbr", "br-"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

/* homeAddresses picks the addresses; lan, a router's LAN interfaces when
 * known (nil: any). */
func homeAddresses(ifs []ifaceAddrs, lan map[string]bool) []string {
	var good, linkLocal []string
	for _, ifc := range ifs {
		if !ifc.Up || ifc.Loop || notHome(ifc.Name) || (lan != nil && !lan[ifc.Name]) {
			continue
		}
		for _, ip := range ifc.Addrs {
			v4 := ip.To4()
			if v4 == nil {
				continue
			}
			if v4.IsLinkLocalUnicast() {
				linkLocal = append(linkLocal, v4.String())
			} else {
				good = append(good, v4.String())
			}
		}
	}
	if len(good) == 0 {
		good = linkLocal
	}
	sort.Strings(good)
	return good
}

/* handleHere is GET /api/hostname: this machine's name, short, and its home
 * addresses. For the NAS page's "Opening the shares". */
func (s *Server) handleHere(w http.ResponseWriter, r *http.Request) {
	name, _ := readHostname()
	name, _, _ = strings.Cut(name, ".")
	var lan map[string]bool
	if f := s.fleetReady(); f != nil {
		f.mu.Lock()
		if f.router && f.known {
			lan = map[string]bool{}
			for n := range f.lan {
				lan[n] = true
			}
		}
		f.mu.Unlock()
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"name": name, "addresses": homeAddresses(readIfaces(), lan)})
}
