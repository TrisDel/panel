package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/conf"
	"panel/internal/durable"
	"panel/internal/firstboot"
	"panel/internal/ifupdown"
)

/* `panelctl ifaces detect` -- what is this machine plugged into?
 *
 * The question a router cannot answer from configuration, because at first
 * boot there is none. `linuxnetinfo.Infer` reads a machine that is already
 * working; this runs before that is possible, and finds out by trying.
 *
 * # IT REPORTS AND DOES NOT WRITE
 *
 * Deliberately, and this is the whole shape of the first step. The live
 * image keeps nothing across a reboot, so there is nothing to write to that
 * would outlast the answer -- and the useful thing right now is seeing what
 * it concludes on real hardware before anything is allowed to act on it.
 *
 * It is the same principle the restore card is built on: nothing changes
 * until somebody has seen what it would do. Acting on this comes after the
 * reports come back right, not before.
 *
 * # WHY udhcpc AND NOT A DHCP CLIENT IN HERE
 *
 * The probe asks the clients the machine has (dhcpcd, dhclient, busybox's
 * udhcpc). Writing a second implementation would mean
 * this command could succeed where the real boot fails, which is the
 * failure mode worth avoiding most.
 */
func ifacesCmd(c *conf.Conf, args []string) error {
	if len(args) == 1 && args[0] == "up" {
		return ifacesUp(c)
	}
	if len(args) == 0 || args[0] != "detect" {
		return fmt.Errorf("usage: panelctl ifaces up | ifaces detect")
	}
	/* --apply is gone (1.98.0; design/appliances.md, decision 6): writing
	 * wan_iface and lan_iface made every machine with two cables a router
	 * at first boot. Nothing becomes a router until somebody chooses it. */
	if len(args) > 1 {
		return fmt.Errorf("unknown option %q (detect only reports; `ifaces up` brings the ports up)", args[1])
	}

	ports, err := firstboot.Ports("/sys")
	if err != nil {
		return fmt.Errorf("reading the network ports: %w", err)
	}
	if len(ports) == 0 {
		fmt.Println("no ethernet ports found")
		return nil
	}

	/* PORTS THAT ARE SWITCHED OFF CANNOT BE ASKED ANYTHING.
	 *
	 * The kernel refuses to report carrier on an administratively down
	 * interface, so a port nobody has brought up looks identical to a port
	 * with no cable in it. On a freshly booted machine that is EVERY port,
	 * and this reported "nothing is plugged in" about a box with both
	 * cables connected -- a claim about somebody's wiring that it had no
	 * evidence for. It was found by somebody bringing the ports up by hand
	 * and running it again.
	 *
	 * So they are brought up here. That is a change, and this command says
	 * it reports only -- which is still true of the CONFIGURATION, and the
	 * output says exactly which ports were switched on so the sentence and
	 * the machine agree. A link brought up is undone by a reboot; nothing
	 * is written anywhere.
	 */
	var raised []string
	for i, p := range ports {
		if p.Up {
			continue
		}
		if out, err := exec.Command("ip", "link", "set", p.Name, "up").CombinedOutput(); err != nil {
			return fmt.Errorf("could not switch on %s: %w: %s",
				p.Name, err, strings.TrimSpace(string(out)))
		}
		raised = append(raised, p.Name)
		ports[i].Up = true
	}
	if len(raised) > 0 {
		fmt.Printf("switched on: %s\n", strings.Join(raised, ", "))
		/* Ethernet autonegotiation takes a moment, and a switch running
		 * spanning tree takes longer. Reading carrier immediately after
		 * bringing a port up answers about a link that has not finished
		 * coming up yet, which is the same false negative one layer down. */
		/* WAITED FOR, NOT SLEPT THROUGH.
		 *
		 * This was a flat four seconds, which is enough when somebody runs
		 * the command by hand on a machine that has been on for a minute,
		 * and is not enough at boot: gigabit autonegotiation to a home
		 * router takes longer, and a switch running spanning tree takes
		 * longer still.
		 *
		 * The symptom was precise and misleading. At boot it reported
		 * "nothing plugged in" and wrote an empty wan_iface; running
		 * `ports` from the console a moment later found the address
		 * immediately. The machine looked like it had a detection bug
		 * when it had a patience bug.
		 *
		 * Polling rather than a longer sleep, so the usual case stays
		 * fast: a link that is already up costs one read.
		 */
		fmt.Print("waiting for the links to come up")
		deadline := time.Now().Add(30 * time.Second)
		for {
			ports, err = firstboot.Ports("/sys")
			if err != nil {
				fmt.Println()
				return fmt.Errorf("re-reading the network ports: %w", err)
			}
			if anyCarrier(ports) || time.Now().After(deadline) {
				break
			}
			fmt.Print(".")
			time.Sleep(time.Second)
		}
		fmt.Println()
	}

	/* Every port at once, not one after another.
	 *
	 * Sequentially, each timeout is paid in turn: four ports with nothing
	 * plugged in is four times the wait, at boot, on a machine somebody is
	 * standing over. They are also independent -- asking eth1 tells you
	 * nothing about eth0 -- so there is no reason to order them.
	 */
	/* Resolved ONCE, before any port is touched. A missing DHCP client is a
	 * fault in the image, not a fact about any particular port, and finding
	 * that out four times in parallel says it four times. */
	prober, proberErr := dhcpProber()

	/* A PROBER THAT COULD NOT RUN IS NOT AN ANSWER ABOUT THE NETWORK.
	 *
	 * If the DHCP client is missing from the image or cannot be executed,
	 * every port reports no lease -- and that is indistinguishable from a
	 * network where nothing answered. The machine would then conclude "no
	 * uplink found" with total confidence, on evidence it never gathered.
	 *
	 * Found by running this inside a minimal root where the probe could
	 * not exec: the report was calm, detailed and wrong. So the failure is
	 * raised instead of being folded into the result, because a broken
	 * image and a quiet network need different people to fix them.
	 * probeUntilLease raises a probe that fails to run the same way.
	 */
	if proberErr != nil {
		for _, p := range ports {
			if p.Carrier {
				return fmt.Errorf("could not probe %s: %w\n"+
					"  this is a fault in the image, not an answer about the "+
					"network -- every port would otherwise report \"no lease\" "+
					"and the uplink would be declared missing without being looked for",
					p.Name, proberErr)
			}
		}
	}

	probes, rounds, err := probeUntilLease(
		func() ([]firstboot.Port, error) { return firstboot.Ports("/sys") },
		func(name string) (string, bool, error) { return askForALease(prober, name) },
		probeRounds, probePause,
		func(round int) {
			fmt.Printf("no port has answered DHCP yet; asking again (%d of %d)\n",
				round, probeRounds)
		})
	if err != nil {
		return err
	}

	a := firstboot.Decide(probes)
	fmt.Println(wrap(a.Why, 76))
	fmt.Println()
	if a.Guessed {
		fmt.Printf("  THIS IS A GUESS. Asked %d times over about %d seconds and no\n",
			rounds, rounds*probeSeconds+(rounds-1)*int(probePause/time.Second))
		fmt.Println("  port answered. If the port given the house side is really")
		fmt.Println("  the uplink, its DHCP server was slow or down: once it answers,")
		fmt.Println("  run this again (the live console's 'ports') and it will be")
		fmt.Println("  decided properly.")
		fmt.Println()
	}
	for _, p := range probes {
		switch {
		case !p.Carrier:
			fmt.Printf("  %-16s switched on, nothing plugged in\n", p.Name)
		case p.Lease:
			fmt.Printf("  %-16s carrier, lease %s\n", p.Name, p.Addr)
		default:
			fmt.Printf("  %-16s carrier, no lease\n", p.Name)
		}
	}
	fmt.Println()
	/* What switching Router on would be offered (1.98.0): the uplink, and
	 * the port that looks like the house side. Chosen on the panel, not
	 * here. */
	fmt.Printf("  the uplink looks like:      %s\n", orNone(a.WAN))
	fmt.Printf("  a LAN port, if Router is on: %s\n", orNone(a.LAN))
	if a.NeedsAHuman {
		fmt.Println()
		fmt.Println("  the ports could not be told apart")
	}
	fmt.Println()
	if len(raised) > 0 {
		fmt.Println("No configuration was written. The ports listed as switched on")
		fmt.Println("were brought up to ask them; a reboot undoes that.")
	} else {
		fmt.Println("Nothing was changed and nothing was written. This reports only.")
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

/* askForALease runs one DHCP client and reports whether anything answered.
 *
 * `-n` so it gives up rather than backgrounding itself, `-q` so it exits
 * once it has an answer, and `-f` to stay in the foreground so the exit
 * status is the answer. `-t`/`-T` bound it to about ten seconds: long
 * enough for a home router, short enough that four dark ports do not make
 * a boot feel broken -- and the whole point of running them together is
 * that this is paid once rather than per port.
 *
 * SUCCESS AND FAILURE ARE BOTH ANSWERS here. A port that times out is
 * reported as "no lease", which Decide reads as "not the WAN" and never on
 * its own as "definitely the LAN" -- see the note there on why the absence
 * is the weaker signal.
 */
/* dhcpProber finds a client that can ASK for a lease without applying it.
 *
 * DEBIAN FIRST, because this runs on Debian. The earlier version looked for
 * `udhcpc` and then for busybox to run the applet through -- which is
 * Alpine's client, pulled into a Debian image purely so the name would
 * resolve. That meant installing busybox for one applet, and then two
 * releases spent on the fact that Debian ships the applet without the
 * symlink. A problem made rather than found.
 *
 * `dhclient -sf /bin/true` is the native equivalent: ask, and run a no-op
 * script instead of configuring anything. udhcpc stays after it, as the
 * fallback the images install busybox for (scripts/debian-image.sh).
 *
 * The returned slice is the command and any fixed arguments; per-interface
 * arguments differ between the two and are added by the caller.
 */
func dhcpProber() ([]string, error) {
	/* dhcpcd first, because its `-T` is exactly this question.
	 *
	 * "Test": discover a lease, print what was offered, configure nothing.
	 * The other two have to be talked into not applying what they find.
	 */
	if p, err := exec.LookPath("dhcpcd"); err == nil {
		return []string{p, "dhcpcd"}, nil
	}
	if p, err := exec.LookPath("dhclient"); err == nil {
		return []string{p, "dhclient"}, nil
	}
	if p, err := exec.LookPath("udhcpc"); err == nil {
		return []string{p, "udhcpc"}, nil
	}
	if p, err := exec.LookPath("busybox"); err == nil {
		return []string{p, "udhcpc", "udhcpc"}, nil
	}
	return nil, fmt.Errorf("no DHCP client found: none of dhcpcd, dhclient, " +
		"udhcpc or busybox is on PATH, so no port can be asked whether " +
		"anything answers it")
}

/* probeTimeoutConf is dhclient's timeout, which has to be a FILE.
 *
 * dhclient has no -timeout option. Passing one makes it print "Unknown
 * command: -timeout" and exit 1 -- which reads as "nothing offered a
 * lease", so every port comes back empty and the uplink is never found.
 * That shipped, and a GK41 that had been getting a lease stopped getting
 * one.
 *
 * Its timeout lives in the config file, so there has to be a config file.
 * Without one it waits 60 seconds per port, which on four ports is four
 * minutes of a boot.
 */
func probeTimeoutConf() (string, error) {
	path := "/run/panel-probe.conf"
	body := []byte("timeout 6;\nretry 1;\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func askForALease(prober []string, iface string) (string, bool, error) {
	/* The two clients take different arguments for the same question.
	 *
	 * dhclient: -1 one attempt, -timeout seconds, -sf a script that does
	 * nothing, -pf/-lf kept out of the way so a probe does not disturb a
	 * real lease file.
	 * udhcpc: -n give up rather than background, -q exit once answered,
	 * -f foreground so the exit status is the answer, -s the script.
	 */
	kind := prober[len(prober)-1]
	bin := prober[0]
	mid := prober[1 : len(prober)-1]

	var args []string
	switch kind {
	case "dhcpcd":
		// -T is dhcpcd's own word for this: discover and report, change
		// nothing. -t bounds the wait.
		// -L: no IPv4LL. Without it dhcpcd, finding no server, gives
		// ITSELF a 169.254 address after a few seconds and exits 0 --
		// which a VM at 1.91.5 reported as "carrier, lease 169.254.85.119"
		// on the port with no DHCP server, and made it the uplink.
		/* -4: IPv4 only, the only answer detection wants. Without it the
		 * probe also runs DHCPv6 and router discovery, and on the house
		 * side of a VM at 1.91.6 it was still alive after 1m41s -- with
		 * "[ip4] [ip6]" and a DHCP6 proxy in its process title --
		 * holding up the whole boot. */
		args = append(mid, "-4", "-L", "-t", "6", "-T", iface)
	case "dhclient":
		conf, err := probeTimeoutConf()
		if err != nil {
			return "", false, err
		}
		// -v because without it dhclient prints NOTHING and the lease is
		// found with no address to report -- the console then says
		// "carrier, lease " with a blank where the address goes. Verified
		// against a real dnsmasq: quiet without it, "bound to <addr>"
		// with it.
		args = append(mid, "-1", "-v", "-cf", conf,
			"-sf", "/bin/true",
			"-pf", "/run/panel-probe.pid", "-lf", "/run/panel-probe.leases",
			iface)
	default:
		args = append(mid, "-i", iface, "-n", "-q", "-f",
			"-t", "3", "-T", "3", "-s", "/bin/true")
	}

	out, err := runProbe(bin, args)
	if err == nil {
		/* A LEASE WE CANNOT NAME IS NOT A LEASE.
		 *
		 * dhclient exits 0 when nothing answered at all -- verified
		 * against a stopped dnsmasq: exit status 0, no address, no
		 * complaint. Trusting the exit status there would report the port
		 * as the uplink and show a blank where the address goes, which is
		 * the "shows a lease nobody can ping" fault in another costume.
		 *
		 * dhcpcd and udhcpc both exit non-zero, correctly. The address is
		 * the evidence, so the address is what is required.
		 */
		addr := leaseAddress(string(out))
		if !isALease(addr) {
			return "", false, nil
		}
		return addr, true, nil
	}
	/* Two different failures wearing one error.
	 *
	 * A non-zero EXIT is the client answering: nothing offered a lease,
	 * which is a fact about the network and exactly what this is asking.
	 * Anything else -- not on PATH, not executable, the kernel refusing to
	 * start it -- means the question was never asked. */
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		/* A NON-ZERO EXIT IS ONLY "NO LEASE" IF THE CLIENT ASKED.
		 *
		 * dhcpcd in test mode takes a lock only one instance can hold. Two
		 * probes at once -- which is how detection ran them until 1.91.5 --
		 * and one of them often exits at once with
		 *
		 *	main: pidfile_lock -1: Operation canceled
		 *	dhcpcd exited
		 *
		 * having sent nothing. That exit was read as "nothing answered on
		 * this port", so the uplink's probe could die unasked and the
		 * house-side address went onto the uplink. Measured on a veth pair
		 * with a real dnsmasq: 2 of 6 parallel runs, 5 of 10 with -4.
		 *
		 * So the evidence of asking is required, as the address is for a
		 * lease. Each client says so in its own words, all recorded from
		 * the real clients:
		 *
		 *	dhcpcd    wan0: soliciting a DHCP lease
		 *	dhclient  DHCPDISCOVER on wan0 to 255.255.255.255 port 67 ...
		 *	busybox   udhcpc: broadcasting discover
		 */
		if !askedForALease(string(out)) {
			return "", false, fmt.Errorf("the DHCP client exited without asking: %s",
				strings.Join(strings.Fields(string(out)), " "))
		}
		return "", false, nil
	}
	return "", false, err
}

/* isALease says whether an address could only have come from a DHCP
 * server.
 *
 * An empty one is not (1.80.x: "a lease we cannot name is not a lease").
 * Nor is 169.254.0.0/16: that is IPv4 link-local, which a client assigns
 * ITSELF when nothing answered -- the opposite of the evidence detection is
 * looking for. dhcpcd does exactly that unless told not to (-L), and a
 * 1.91.5 VM showed its self-assigned address as a lease and made the port
 * with no DHCP server the uplink. Rejected here as well as switched off,
 * so a client or version that does it anyway cannot repeat it.
 */
func isALease(addr string) bool {
	ip := net.ParseIP(addr)
	if ip == nil || ip.To4() == nil {
		return false
	}
	return !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsLoopback()
}

// askedForALease says whether a DHCP client's output shows it sent a
// request. See the note in askForALease.
func askedForALease(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "soliciting") || strings.Contains(low, "discover")
}

/* leaseAddress pulls the offered address out of udhcpc's own output.
 *
 * CASE-INSENSITIVE, and that is not defensive programming. The first
 * version matched "Lease of " with a capital L, which is how the message
 * is usually quoted -- and busybox 1.37 prints
 *
 *	lease of %s obtained from %s, lease time %u%s
 *
 * in lower case. Read out of the shipped binary with `strings`, not
 * recalled. So the parser would have returned nothing on every real lease
 * and the report would have said "carrier, lease " with an empty address
 * on a machine where everything worked.
 *
 * Separate and pure so it can be tested against recorded output rather
 * than against a network.
 */
func leaseAddress(out string) string {
	for _, line := range strings.Split(out, "\n") {
		low := strings.ToLower(line)
		/* dhclient says "bound to 192.168.1.111 -- renewal in ...";
		 * busybox says "lease of 192.168.1.111 obtained from ...". Both,
		 * because both clients are reachable from here. */
		/* Three clients, three wordings, all verified against a real
		 * dnsmasq rather than remembered:
		 *   busybox  lease of 10.55.0.67 obtained from ...
		 *   dhclient bound to 10.55.0.67 -- renewal in ...
		 *   dhcpcd   new_ip_address='10.55.0.67'
		 */
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "new_ip_address='"); ok {
			return strings.TrimSuffix(v, "'")
		}
		marker := "lease of "
		i := strings.Index(low, marker)
		if i < 0 {
			marker = "bound to "
			i = strings.Index(low, marker)
		}
		if i < 0 {
			continue
		}
		rest := line[i+len(marker):]
		if j := strings.IndexAny(rest, " ,"); j > 0 {
			return rest[:j]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

/* wrap breaks a sentence to fit a console.
 *
 * `Decide` writes whole sentences on purpose -- they are read off a screen
 * by somebody standing at a router -- and the longest runs to 183
 * characters. On a real console that is not wrapped kindly; it is cut at
 * the right edge, and a photograph of a GK41 showed the explanation of
 * which port was the uplink ending in "There is no separate L".
 *
 * 76 rather than 80: a console is 80 wide and something is usually
 * indented, and a line that exactly fits wraps anyway on a terminal that
 * counts differently.
 */
func wrap(s string, width int) string {
	var out, line strings.Builder
	for _, word := range strings.Fields(s) {
		if line.Len() > 0 && line.Len()+1+len(word) > width {
			out.WriteString(line.String())
			out.WriteString("\n")
			line.Reset()
		}
		if line.Len() > 0 {
			line.WriteString(" ")
		}
		line.WriteString(word)
	}
	out.WriteString(line.String())
	return out.String()
}

// anyCarrier reports whether anything is plugged into anything, which is
// the thing worth waiting for: until one link is up there is nothing to
// ask, and once one is up the rest have had the same chance.
func anyCarrier(ports []firstboot.Port) bool {
	for _, p := range ports {
		if p.Carrier {
			return true
		}
	}
	return false
}

/* bringUpUplink writes the dhcp stanza and runs ifup.
 *
 * SetInterface replaces the stanza for this port and leaves every other
 * line of the file alone, including ones this package does not understand
 * -- which is why it is used rather than appending to the file. A live
 * image that rewrote somebody's /etc/network/interfaces would be doing the
 * one thing an appliance must not.
 *
 * ifdown first and its failure ignored: a port that was not up cannot be
 * taken down, and that is not an error. The same pair the broker runs in
 * interface_verbs.go.
 */
/* upEveryPort makes every port the file does not mention a DHCP client
 * and brings the ports up (1.98.0; design/appliances.md, decisions 1 and
 * 6: a fresh machine is a network member, not a router).
 *
 * `allow-hotplug`, not `auto`: a port with no cable must not hold the boot
 * while its DHCP client waits for a carrier. The client is dhcpcd (the
 * image has no dhclient since 1.98.0), which keeps asking and, while
 * nothing answers, gives the port a link-local address (169.254.x.x) --
 * so a laptop plugged straight into it can still reach the panel.
 *
 * PORTS THE FILE ALREADY NAMES ARE LEFT ALONE. Run again from the console
 * ('ports'), this must not turn a LAN port set up by switching Router on
 * back into a DHCP client. panel.conf is not touched: wan_iface and
 * lan_iface are the Router module's to set.
 *
 * All of them are brought up at once, because each ifup may wait for its
 * client, and one port's wait says nothing about another's. */
func upEveryPort(c *conf.Conf, ports []string) error {
	path := c.Str("interfaces_conf", "/etc/network/interfaces")
	body, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	f := ifupdown.Parse(string(body))
	/* NAMED: an IPv4 stanza of its own. A port only on an `auto` or
	 * `allow-hotplug` line -- "auto lo eth0 eth1" names several -- gets its
	 * stanza and keeps the line as it is (review, 1.98.0); one with only an
	 * inet6 stanza gets an IPv4 one beside it. */
	hasInet := map[string]bool{}
	for _, i := range f.Interfaces() {
		if i.Family == "inet" {
			hasInet[i.Name] = true
		}
	}
	onAutoLine := map[string]bool{}
	for _, l := range f.Lines {
		if l.Kind == ifupdown.KindAuto {
			for _, n := range strings.Fields(l.Raw)[1:] {
				onAutoLine[n] = true
			}
		}
	}
	var added []string
	for _, p := range ports {
		if !portNameRE.MatchString(p) {
			return fmt.Errorf("%q is not an interface name", p)
		}
		if hasInet[p] {
			continue
		}
		if n := len(f.Lines); n > 0 && strings.TrimSpace(f.Lines[n-1].Raw) != "" {
			f.Lines = append(f.Lines, ifupdown.Line{Kind: ifupdown.KindComment, Raw: ""})
		}
		if !onAutoLine[p] {
			f.Lines = append(f.Lines, ifupdown.Line{Kind: ifupdown.KindAuto, Iface: p, Raw: "allow-hotplug " + p})
		}
		f.Lines = append(f.Lines, ifupdown.Line{Kind: ifupdown.KindIface, Iface: p, Family: "inet",
			Method: "dhcp", Raw: "iface " + p + " inet dhcp"})
		added = append(added, p)
	}
	if len(added) > 0 {
		if err := durable.WriteFile(path, []byte(f.Render()), 0o644); err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
		fmt.Printf("  wrote  %s as DHCP clients\n", strings.Join(added, ", "))
		fmt.Printf("  into %s\n", path)
	}
	if _, err := exec.LookPath("ifup"); err != nil {
		return fmt.Errorf("ifup is not installed, so nothing brought the ports up")
	}
	var wg sync.WaitGroup
	lines := make([]string, len(ports))
	for i, p := range ports {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			out, err := exec.Command("ifup", p).CombinedOutput()
			if err != nil {
				lines[i] = fmt.Sprintf("  %s: %v: %s", p, err, strings.TrimSpace(string(out)))
				return
			}
			lines[i] = "  brought " + p + " up"
		}(i, p)
	}
	wg.Wait()
	for _, l := range lines {
		fmt.Println(l)
	}
	return nil
}

// wiredPorts is the names of the ports that are not Wi-Fi.
func wiredPorts(sys string, ports []firstboot.Port) []string {
	var names []string
	for _, p := range ports {
		if !isWireless(sys, p.Name) {
			names = append(names, p.Name)
		}
	}
	return names
}

func isWireless(sys, name string) bool {
	for _, marker := range []string{"wireless", "phy80211"} {
		if _, err := os.Stat(sys + "/class/net/" + name + "/" + marker); err == nil {
			return true
		}
	}
	return false
}

// portNameRE is what may be written as an interface and handed to ifup.
var portNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`)

/* ifacesUp is `panelctl ifaces up`: every wired port, see upEveryPort.
 * Not Wi-Fi (review, 1.98.0): a card that later runs as an access point
 * would carry a DHCP client, and its link-local address would be offered
 * as the LAN address when Router is switched on. */
func ifacesUp(c *conf.Conf) error {
	ports, err := firstboot.Ports("/sys")
	if err != nil {
		return fmt.Errorf("reading the network ports: %w", err)
	}
	names := wiredPorts("/sys", ports)
	if len(names) == 0 {
		fmt.Println("no ethernet ports found")
		return nil
	}
	return upEveryPort(c, names)
}

/* ASK AGAIN BEFORE DECIDING THAT NOTHING ANSWERS.
 *
 * Detection used to ask each port once, with a six-second timeout, as soon
 * as ANY port had a link -- and when no port answered it put the
 * house-side address on the first port it had. On a VM whose uplink's DHCP
 * did not answer in that window (1.91.4), that port was the uplink:
 * 192.168.50.1 on enp1s0 and no WAN at all, shown on the console as though
 * it had been decided.
 *
 * A DHCP server that misses one six-second window is ordinary: a switch
 * port still in its STP listening state, an ISP modem still booting, a
 * link that came up after the first carrier did. So a round with no lease
 * is followed by another, re-reading the ports each time so a link that
 * has only just come up is asked too. The first round in which ANY port
 * answers ends it -- every port with a carrier was asked in that same
 * round, so two answering (the ambiguous case) is still seen.
 *
 * Only when every round comes back empty does Decide fall back, and then
 * it says it guessed.
 */
const (
	probeRounds   = 4
	probePause    = 5 * time.Second
	probeSeconds  = 6 // the per-probe timeout each client is given
	probeAttempts = 3 // a probe that could not ask is tried this often
)

// retryPause is how long before a probe that could not ask is tried again.
// A variable so the tests do not sleep.
var retryPause = time.Second

func probeUntilLease(
	readPorts func() ([]firstboot.Port, error),
	ask func(name string) (string, bool, error),
	rounds int, pause time.Duration, progress func(round int),
) ([]firstboot.Probe, int, error) {
	var probes []firstboot.Probe
	for round := 1; round <= rounds; round++ {
		if round > 1 {
			progress(round)
			time.Sleep(pause)
		}
		ports, err := readPorts()
		if err != nil {
			return nil, round, fmt.Errorf("re-reading the network ports: %w", err)
		}
		/* ONE PORT AT A TIME. dhcpcd, the preferred client, cannot run two
		 * probes at once -- see askForALease. It gives up after six
		 * seconds, so a round costs a few seconds per port with a carrier.
		 *
		 * And a probe that did not get as far as asking is asked again,
		 * twice, before it is reported: something else holding a lock for a
		 * moment is not a fault in the image, and folding it into "no
		 * lease" is how the uplink was lost. */
		probes = make([]firstboot.Probe, len(ports))
		for i, p := range ports {
			probes[i] = firstboot.Probe{Name: p.Name, Carrier: p.Carrier}
			if !p.Carrier {
				// Nothing plugged in: a DHCP client would wait out its whole
				// timeout to tell us what the carrier file already said.
				continue
			}
			var addr string
			var ok bool
			var err error
			for attempt := 1; attempt <= probeAttempts; attempt++ {
				addr, ok, err = ask(p.Name)
				if err == nil {
					break
				}
				time.Sleep(retryPause)
			}
			if err != nil {
				return nil, round, fmt.Errorf("could not probe %s: %w\n"+
					"  this is a fault in the image, not an answer about the "+
					"network -- every port would otherwise report \"no lease\" "+
					"and the uplink would be declared missing without being looked for",
					p.Name, err)
			}
			probes[i].Lease = ok
			probes[i].Addr = addr
		}
		for _, p := range probes {
			if p.Lease {
				return probes, round, nil
			}
		}
	}
	return probes, rounds, nil
}

/* runProbe runs one DHCP client probe and makes sure it ENDS.
 *
 * Every client is given a timeout of its own, and that was trusted. On
 * Debian 13's dhcpcd it was not enough: with -L (1.91.6) there is no
 * link-local address to end on, and the probe on a port with no DHCP
 * server ran for minutes, so the boot waited on it and the console never
 * came up. Found in a VM with the debug shell: `dhcpcd: enp2s0 [ip4] [ip6]`
 * at 01:41 elapsed.
 *
 * So the limit is enforced here, whatever the client does: a few seconds
 * past its own timeout, the whole process GROUP is killed -- dhcpcd forks
 * privilege-separation helpers, and a helper left behind still holds the
 * lock the next probe needs (1.91.5). What it printed up to then is
 * returned with an ExitError, so askForALease judges it like any other
 * silent port: asked and nothing answered, or never asked at all.
 */
var probeKillAfter = time.Duration(probeSeconds+4) * time.Second

func runProbe(bin string, args []string) ([]byte, error) {
	var out bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stopProbesOnSignal()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pgid := cmd.Process.Pid
	liveProbes.Store(pgid, true)
	defer liveProbes.Delete(pgid)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-time.After(probeKillAfter):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		err := <-done
		fmt.Fprintf(&out, "\n(stopped by panelctl after %s)\n", probeKillAfter)
		return out.Bytes(), err
	}
}

/* A PROBE OUTLIVES PANELCTL unless panelctl ends it.
 *
 * Each probe runs in a process group of its own so it can be killed whole,
 * and that same choice takes it out of reach of whatever stops panelctl: a
 * Ctrl-C at the console's 'ports' goes to the terminal's foreground group,
 * and the boot's `timeout` signals panelctl alone. Either way dhcpcd would
 * carry on, holding the lock the next probe needs (1.91.5) -- exactly the
 * state the VM was found in. So on SIGINT or SIGTERM every probe still
 * running is killed first, and panelctl exits as the signal asked.
 */
var (
	liveProbes sync.Map // process group id -> true
	signalOnce sync.Once
)

func stopProbes() {
	liveProbes.Range(func(k, _ any) bool {
		_ = syscall.Kill(-k.(int), syscall.SIGKILL)
		return true
	})
}

func stopProbesOnSignal() {
	signalOnce.Do(func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			s := <-ch
			stopProbes()
			fmt.Fprintf(os.Stderr, "\npanelctl: stopped by %s; the DHCP probes were stopped too\n", s)
			os.Exit(128 + int(s.(syscall.Signal)))
		}()
	})
}
