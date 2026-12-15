package firstboot

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

/* Which ports are worth probing at all, read from sysfs.
 *
 * Read from /sys rather than by running `ip`: this is the first thing that
 * happens on a machine nobody has configured, and parsing a command's
 * output adds a dependency and a format to get wrong for facts the kernel
 * already publishes as files. It also makes the whole thing testable
 * against a directory tree, which is the point -- these paths are reached
 * on hardware with no keyboard.
 *
 * `type` is the ARPHRD constant. 1 is Ethernet; a WireGuard interface is
 * 65534 and loopback is 772, so the test excludes both without naming
 * either. A `device` symlink is what separates a real NIC from a
 * kernel-made interface (bridges, bonds, ifb, veth): those have no device
 * behind them.
 */

// Port is a network port before anything has been tried on it.
type Port struct {
	Name string
	// Up is the ADMINISTRATIVE state: has anybody switched this port on.
	// Distinct from Carrier, and the distinction is the whole point --
	// see the note on Carrier below.
	Up      bool
	Carrier bool
}

// Ports lists the physical Ethernet ports, in a stable order.
//
// root is the sysfs mount point, so a test can hand it a directory. In
// normal use it is "/sys".
func Ports(root string) ([]Port, error) {
	dir := filepath.Join(root, "class", "net")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var out []Port
	for _, e := range entries {
		name := e.Name()
		if name == "lo" {
			continue
		}
		base := filepath.Join(dir, name)

		// Not Ethernet: loopback, tunnels, WireGuard.
		if strings.TrimSpace(readFile(base, "type")) != "1" {
			continue
		}
		// No device behind it: a bridge, bond, veth or ifb that the kernel
		// made, not a socket somebody can plug a cable into.
		if _, err := os.Readlink(filepath.Join(base, "device")); err != nil {
			continue
		}

		/* Carrier reads as an ERROR, not as 0, when the interface is
		 * administratively down -- the kernel refuses to answer rather
		 * than saying "no".
		 *
		 * THIS COMMENT USED TO CLAIM THE CALLER BROUGHT PORTS UP FIRST.
		 * It did not. So a port nobody had switched on read as carrier
		 * false and was reported as "nothing plugged in" -- a statement
		 * about somebody's cabling that the code had never checked. On a
		 * freshly booted GK41 all three ports said that while the cables
		 * were in.
		 *
		 * Up is now reported separately and the caller switches ports on
		 * before believing anything about carrier. A down port is not a
		 * port with no cable, and the two need different words.
		 */
		flags := strings.TrimSpace(readFile(base, "flags"))
		out = append(out, Port{
			Name:    name,
			Up:      ifaceIsUp(flags),
			Carrier: strings.TrimSpace(readFile(base, "carrier")) == "1",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func readFile(base, name string) string {
	b, err := os.ReadFile(filepath.Join(base, name))
	if err != nil {
		return ""
	}
	return string(b)
}

/* ifaceIsUp reads IFF_UP out of the flags field.
 *
 * /sys/class/net/X/flags is the interface flags as hex, so a live port
 * reads 0x1003 -- IFF_UP|IFF_BROADCAST|IFF_MULTICAST. Bit 0 is IFF_UP and
 * is the administrative switch, not the cable.
 *
 * operstate is not used for this: it says "down" both for a port nobody
 * switched on and for a port with no cable, which is exactly the
 * distinction being drawn.
 */
func ifaceIsUp(flags string) bool {
	if flags == "" {
		return false
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(flags, "0x"), 16, 64)
	if err != nil {
		return false
	}
	return n&0x1 != 0
}
