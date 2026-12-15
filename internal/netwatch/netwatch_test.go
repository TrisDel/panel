//go:build linux

package netwatch

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func nlattr(t uint16, v []byte) []byte {
	l := 4 + len(v)
	b := make([]byte, (l+3)&^3)
	binary.NativeEndian.PutUint16(b[0:2], uint16(l))
	binary.NativeEndian.PutUint16(b[2:4], t)
	copy(b[4:], v)
	return b
}

func msg(typ uint16, body []byte, as ...[]byte) syscall.NetlinkMessage {
	d := append([]byte{}, body...)
	for _, a := range as {
		d = append(d, a...)
	}
	return syscall.NetlinkMessage{Header: syscall.NlMsghdr{Type: typ}, Data: d}
}

func linkMsg(typ uint16, idx int32, flags uint32, name string) syscall.NetlinkMessage {
	b := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint32(b[4:8], uint32(idx))
	binary.NativeEndian.PutUint32(b[8:12], flags)
	return msg(typ, b, nlattr(iflaIfname, append([]byte(name), 0)))
}

func addrMsg(typ uint16, idx int32, ip string, prefix int) syscall.NetlinkMessage {
	b := make([]byte, syscall.SizeofIfAddrmsg)
	b[0] = syscall.AF_INET
	b[1] = byte(prefix)
	binary.NativeEndian.PutUint32(b[4:8], uint32(idx))
	return msg(typ, b, nlattr(ifaLocal, net.ParseIP(ip).To4()))
}

func routeMsg(typ uint16, gw string, oif int32, dstLen byte, metric ...uint32) syscall.NetlinkMessage {
	b := make([]byte, syscall.SizeofRtMsg)
	b[0] = syscall.AF_INET
	b[1] = dstLen
	b[4] = rtTableMain
	b[7] = rtnUnicast
	o := make([]byte, 4)
	binary.NativeEndian.PutUint32(o, uint32(oif))
	as := [][]byte{nlattr(rtaGateway, net.ParseIP(gw).To4()), nlattr(rtaOif, o)}
	if len(metric) > 0 {
		p := make([]byte, 4)
		binary.NativeEndian.PutUint32(p, metric[0])
		as = append(as, nlattr(rtaPriority, p))
	}
	return msg(typ, b, as...)
}

func neighMsg(typ uint16, idx int32, ip, mac string, state uint16) syscall.NetlinkMessage {
	b := make([]byte, 12)
	b[0] = syscall.AF_INET
	binary.NativeEndian.PutUint32(b[4:8], uint32(idx))
	binary.NativeEndian.PutUint16(b[8:10], state)
	hw, _ := net.ParseMAC(mac)
	return msg(typ, b, nlattr(ndaDst, net.ParseIP(ip).To4()), nlattr(ndaLladdr, hw))
}

const reachable, stale = 0x02, 0x04

/* The kernel says more than changed; only a change is reported. */
func TestOnlyWhatChangedIsReported(t *testing.T) {
	st := NewState()
	up := uint32(iffUp | iffLowerUp)
	// Read whole at the start: nothing reported.
	for _, m := range []syscall.NetlinkMessage{
		linkMsg(syscall.RTM_NEWLINK, 2, up, "eth0"),
		linkMsg(syscall.RTM_NEWLINK, 3, up, "eth1"),
		addrMsg(syscall.RTM_NEWADDR, 2, "192.168.1.20", 24),
		routeMsg(syscall.RTM_NEWROUTE, "192.168.1.1", 2, 0),
		neighMsg(syscall.RTM_NEWNEIGH, 3, "192.168.50.10", "aa:00:00:00:00:01", reachable),
	} {
		if cs := st.Apply(m, false); len(cs) != 0 {
			t.Fatalf("reading the tables reported %v", cs)
		}
	}
	one := func(m syscall.NetlinkMessage) []Change { return st.Apply(m, true) }

	// The same again (a Wi-Fi scan, a lifetime refresh): nothing.
	if cs := one(linkMsg(syscall.RTM_NEWLINK, 2, up, "eth0")); len(cs) != 0 {
		t.Errorf("an unchanged link: %v", cs)
	}
	if cs := one(addrMsg(syscall.RTM_NEWADDR, 2, "192.168.1.20", 24)); len(cs) != 0 {
		t.Errorf("an unchanged address: %v", cs)
	}
	// A neighbour stepping REACHABLE -> STALE is the same device, here.
	if cs := one(neighMsg(syscall.RTM_NEWNEIGH, 3, "192.168.50.10", "aa:00:00:00:00:01", stale)); len(cs) != 0 {
		t.Errorf("a neighbour going stale: %v", cs)
	}

	// The cable out.
	cs := one(linkMsg(syscall.RTM_NEWLINK, 2, iffUp, "eth0"))
	if len(cs) != 1 || cs[0].Kind != "link" || cs[0].Iface != "eth0" || cs[0].Up {
		t.Errorf("cable out: %+v", cs)
	}
	// The address and the way out go.
	cs = one(addrMsg(syscall.RTM_DELADDR, 2, "192.168.1.20", 24))
	if len(cs) != 1 || cs[0].Kind != "address" || cs[0].Added || cs[0].Addr != "192.168.1.20" {
		t.Errorf("address lost: %+v", cs)
	}
	cs = one(routeMsg(syscall.RTM_DELROUTE, "192.168.1.1", 2, 0))
	if len(cs) != 1 || cs[0].Kind != "route" || cs[0].Remaining != 0 || cs[0].Iface != "eth0" {
		t.Errorf("way out lost: %+v", cs)
	}
	// A route that is not the default is not the way out.
	if cs := one(routeMsg(syscall.RTM_NEWROUTE, "10.0.0.1", 3, 8)); len(cs) != 0 {
		t.Errorf("a route to 10/8: %v", cs)
	}
	// A new device, and the same device on a second address: one arrival.
	cs = one(neighMsg(syscall.RTM_NEWNEIGH, 3, "192.168.50.11", "aa:00:00:00:00:02", reachable))
	if len(cs) != 1 || cs[0].Kind != "neighbour" || !cs[0].Added || cs[0].MAC != "aa:00:00:00:00:02" {
		t.Errorf("a device arriving: %+v", cs)
	}
	if cs := one(neighMsg(syscall.RTM_NEWNEIGH, 3, "192.168.50.12", "aa:00:00:00:00:02", reachable)); len(cs) != 0 {
		t.Errorf("a second address of a device: %v", cs)
	}
	one(neighMsg(syscall.RTM_DELNEIGH, 3, "192.168.50.11", "aa:00:00:00:00:02", 0))
	cs = one(neighMsg(syscall.RTM_NEWNEIGH, 3, "192.168.50.12", "aa:00:00:00:00:02", 0x20))
	if len(cs) != 1 || cs[0].Added {
		t.Errorf("a device gone (failed): %+v", cs)
	}
	// An interface that appears, and goes.
	cs = one(linkMsg(syscall.RTM_NEWLINK, 9, iffUp, "wg0"))
	if len(cs) != 1 || !cs[0].New {
		t.Errorf("a new link: %+v", cs)
	}
	cs = one(linkMsg(syscall.RTM_DELLINK, 9, 0, "wg0"))
	if len(cs) != 1 || !cs[0].Gone || cs[0].Iface != "wg0" {
		t.Errorf("a link gone: %+v", cs)
	}
}

// After the kernel dropped messages, what differs is found by comparing.
func TestResyncReportsTheDifference(t *testing.T) {
	old, now := NewState(), NewState()
	up := uint32(iffUp | iffLowerUp)
	old.Apply(linkMsg(syscall.RTM_NEWLINK, 2, up, "eth0"), false)
	old.Apply(routeMsg(syscall.RTM_NEWROUTE, "192.168.1.1", 2, 0), false)
	old.Apply(neighMsg(syscall.RTM_NEWNEIGH, 2, "192.168.1.5", "aa:00:00:00:00:05", reachable), false)
	now.Apply(linkMsg(syscall.RTM_NEWLINK, 2, iffUp, "eth0"), false)
	now.Apply(addrMsg(syscall.RTM_NEWADDR, 2, "169.254.3.3", 16), false)
	kinds := map[string]int{}
	for _, c := range Diff(old, now) {
		kinds[c.Kind]++
	}
	if kinds["link"] != 1 || kinds["route"] != 1 || kinds["address"] != 1 || kinds["neighbour"] != 1 {
		t.Errorf("%v", kinds)
	}
}

// The real kernel's tables can be read (the loopback, at least).
func TestTheKernelsTablesCanBeRead(t *testing.T) {
	st, err := Read()
	if err != nil {
		t.Skipf("no rtnetlink here: %v", err)
	}
	found := false
	for _, l := range st.links {
		if l.name == "lo" {
			found = true
		}
	}
	if !found {
		t.Errorf("no loopback in %v", st.links)
	}
}

/* The real thing, where it may be tried: an address given to the loopback
 * and taken away, heard as it happens. Skipped where that is not allowed. */
func TestAChangeIsHeardAsItHappens(t *testing.T) {
	const addr = "10.99.77.1"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Change, 64)
	go Watch(ctx, func(cs []Change) {
		for _, c := range cs {
			if c.Kind == "address" && c.Addr == addr {
				got <- c
			}
		}
	})
	time.Sleep(300 * time.Millisecond)
	if err := exec.Command("ip", "addr", "add", addr+"/32", "dev", "lo").Run(); err != nil {
		t.Skipf("cannot change an address here: %v", err)
	}
	removed := false
	defer func() {
		if !removed {
			exec.Command("ip", "addr", "del", addr+"/32", "dev", "lo").Run()
		}
	}()
	for _, added := range []bool{true, false} {
		if !added {
			exec.Command("ip", "addr", "del", addr+"/32", "dev", "lo").Run()
			removed = true
		}
		select {
		case c := <-got:
			if c.Added != added || c.Iface != "lo" {
				t.Errorf("%+v", c)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("not heard (added %v)", added)
		}
	}
	// Once each: the kernel's second word about it is no change.
	select {
	case c := <-got:
		t.Errorf("heard again: %+v", c)
	case <-time.After(300 * time.Millisecond):
	}
}

// dnsmasq's lease file, written in place and replaced by a rename.
func TestAFileBeingWrittenIsHeard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dnsmasq.leases")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan struct{}, 16)
	go WatchFile(ctx, path, func() { got <- struct{}{} })
	time.Sleep(200 * time.Millisecond)
	os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o644)
	select {
	case <-got:
		t.Error("another file in the directory was reported")
	case <-time.After(300 * time.Millisecond):
	}
	os.WriteFile(path, []byte("lease"), 0o644)
	for _, step := range []string{"written", "replaced"} {
		select {
		case <-got:
		case <-time.After(3 * time.Second):
			t.Fatalf("not heard when %s", step)
		}
		for len(got) > 0 {
			<-got
		}
		if step == "written" {
			os.WriteFile(path+".new", []byte("lease2"), 0o644)
			os.Rename(path+".new", path)
		}
	}
}

/* What a real router says that is no change: a port leaving the bridge,
 * a default route put back with another metric, the broadcast and
 * multicast entries of the neighbour table. */
func TestWhatARouterSaysThatIsNoChange(t *testing.T) {
	st := NewState()
	up := uint32(iffUp | iffLowerUp)
	st.Apply(linkMsg(syscall.RTM_NEWLINK, 4, up, "wlan0"), false)
	st.Apply(routeMsg(syscall.RTM_NEWROUTE, "192.168.1.1", 4, 0, 100), false)

	bridged := linkMsg(syscall.RTM_DELLINK, 4, up, "wlan0")
	bridged.Data[0] = syscall.AF_BRIDGE
	if cs := st.Apply(bridged, true); len(cs) != 0 {
		t.Errorf("a port leaving the bridge: %v", cs)
	}
	if cs := st.Apply(linkMsg(syscall.RTM_NEWLINK, 4, up, "wlan0"), true); len(cs) != 0 {
		t.Errorf("the port back: %v", cs)
	}

	st.Apply(routeMsg(syscall.RTM_NEWROUTE, "192.168.1.1", 4, 0, 600), true)
	cs := st.Apply(routeMsg(syscall.RTM_DELROUTE, "192.168.1.1", 4, 0, 100), true)
	if len(cs) != 1 || cs[0].Remaining != 1 {
		t.Errorf("a route put back with another metric: %+v", cs)
	}

	for _, mac := range []string{"01:00:5e:00:00:fb", "33:33:00:00:00:01", "ff:ff:ff:ff:ff:ff"} {
		if cs := st.Apply(neighMsg(syscall.RTM_NEWNEIGH, 4, "224.0.0.251", mac, reachable), true); len(cs) != 0 {
			t.Errorf("%s is a device: %v", mac, cs)
		}
	}
	if cs := st.Apply(neighMsg(syscall.RTM_NEWNEIGH, 4, "192.168.1.255", "aa:00:00:00:00:07", 0x40), true); len(cs) != 0 {
		t.Errorf("a NOARP entry is a device: %v", cs)
	}
}
