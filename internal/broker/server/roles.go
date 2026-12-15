package server

import (
	"fmt"
	"strings"
	"sync"

	"panel/internal/conf"
)

/* NetRoles is which interface faces which way (1.97.0): the LAN port, its
 * address, and the uplink. Read from panel.conf at start, as lan_iface,
 * lan_addr and wan_iface always were -- and, since switching Router on for a
 * device that is not a router chooses a LAN port (design/appliances.md,
 * decisions 16-18), changeable while the broker runs. Every subject reads
 * them through here, so a change is seen by all of them at once; Set writes
 * panel.conf first, so what the machine runs and what it starts with next
 * time agree. */
type NetRoles struct {
	mu       sync.RWMutex
	lan      string
	lanAddr  string
	wan      string
	confPath string
	/* lanPorts is the ports the home network is made of when it is more
	 * than one (1.213.0, ports.go): lan is then the bridge, LANBridge, and
	 * these its members. Empty when lan is a port of its own. */
	lanPorts []string
}

// NewNetRoles holds the roles; confPath is panel.conf ("" keeps them in
// memory only, for tests).
func NewNetRoles(lan, lanAddr, wan, confPath string) *NetRoles {
	return &NetRoles{lan: lan, lanAddr: lanAddr, wan: wan, confPath: confPath}
}

/* WithLanPorts is the home network's member ports as panel.conf's
 * lan_ports says (1.213.0): only when lan_iface is the bridge -- a backup
 * restored with another LAN chosen leaves the key, and it means nothing. */
func (r *NetRoles) WithLanPorts(ports []string) *NetRoles {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lan == LANBridge {
		r.lanPorts = append([]string(nil), ports...)
	}
	return r
}

// LanPorts is the ports the home network is made of: the bridge's
// members, or the LAN port alone; none when there is no LAN.
func (r *NetRoles) LanPorts() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.lan == "" {
		return nil
	}
	if r.lan == LANBridge {
		return append([]string(nil), r.lanPorts...)
	}
	return []string{r.lan}
}

// HomePort says a port is one the home network is made of.
func (r *NetRoles) HomePort(iface string) bool {
	for _, p := range r.LanPorts() {
		if p == iface {
			return true
		}
	}
	return false
}

func (r *NetRoles) Lan() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lan
}

func (r *NetRoles) LanAddr() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lanAddr
}

func (r *NetRoles) Wan() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.wan
}

// SetLAN records a new LAN port and address: panel.conf first, then here.
func (r *NetRoles) SetLAN(lan, lanAddr string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.confPath != "" {
		c, err := conf.Load(r.confPath)
		if err != nil {
			return fmt.Errorf("reading %s: %w", r.confPath, err)
		}
		if err := c.SetKeys(map[string]string{"lan_iface": lan, "lan_addr": lanAddr}); err != nil {
			return fmt.Errorf("writing %s: %w", r.confPath, err)
		}
	}
	r.lan, r.lanAddr = lan, lanAddr
	if lan != LANBridge {
		r.lanPorts = nil
	}
	return nil
}

/* SetPorts records which ports do what (1.213.0, ports.go): the home
 * network's port -- the bridge when it is made of more than one, with its
 * members -- its address, and the internet's port. panel.conf first. */
func (r *NetRoles) SetPorts(lan, lanAddr string, members []string, wan string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if lan != LANBridge {
		members = nil
	}
	if r.confPath != "" {
		c, err := conf.Load(r.confPath)
		if err != nil {
			return fmt.Errorf("reading %s: %w", r.confPath, err)
		}
		if err := c.SetKeys(map[string]string{"lan_iface": lan, "lan_addr": lanAddr,
			"lan_ports": strings.Join(members, ","), "wan_iface": wan}); err != nil {
			return fmt.Errorf("writing %s: %w", r.confPath, err)
		}
	}
	r.lan, r.lanAddr, r.wan = lan, lanAddr, wan
	r.lanPorts = append([]string(nil), members...)
	return nil
}
