package netprobe

import (
	"strings"

	"panel/internal/linuxnetinfo"
)

/* Link is a cable that matters (1.144.0): the uplink, and each port with
 * the home's network on it. Up is a carrier; SpeedMbps what the port
 * agreed with the other end (0: not said -- a bridge, a Wi-Fi radio). */
type Link struct {
	Name      string `json:"name"`
	Role      string `json:"role"` // "wan" or "lan"
	Up        bool   `json:"up"`
	SpeedMbps int    `json:"speed_mbps,omitempty"`
}

/* Links picks the uplink and the home's network out of the interfaces:
 * the uplink by the default route, or -- once its cable is out and the
 * route went with it -- by the name it last had (knownWAN); the home's
 * network as Infer says, and a bridge with a private address, which
 * Infer counts among the kernel's own. speed reads a port's speed. */
func Links(list []linuxnetinfo.Interface, facts []linuxnetinfo.Fact, knownWAN string, speed func(name string) int) []Link {
	role := map[string]string{}
	for _, f := range facts {
		if f.Role == linuxnetinfo.Wan || f.Role == linuxnetinfo.Lan {
			role[f.Interface] = string(f.Role)
		}
	}
	haveWAN := false
	for _, r := range role {
		haveWAN = haveWAN || r == "wan"
	}
	var out []Link
	for _, i := range list {
		r := role[i.Name]
		if r == "" && i.Kind == "bridge" && privateV4(i) {
			r = "lan"
		}
		if r == "" && !haveWAN && knownWAN != "" && i.Name == knownWAN {
			r = "wan"
		}
		if r == "" {
			continue
		}
		l := Link{Name: i.Name, Role: r, Up: i.Active()}
		if speed != nil && l.Up {
			if s := speed(i.Name); s > 0 {
				l.SpeedMbps = s
			}
		}
		out = append(out, l)
	}
	return out
}

func privateV4(i linuxnetinfo.Interface) bool {
	for _, a := range i.Addresses {
		if a.Family != "inet" {
			continue
		}
		if strings.HasPrefix(a.Addr, "10.") || strings.HasPrefix(a.Addr, "192.168.") {
			return true
		}
		var b int
		if strings.HasPrefix(a.Addr, "172.") {
			for _, c := range strings.TrimPrefix(a.Addr, "172.") {
				if c < '0' || c > '9' {
					break
				}
				b = b*10 + int(c-'0')
			}
			if b >= 16 && b <= 31 {
				return true
			}
		}
	}
	return false
}
