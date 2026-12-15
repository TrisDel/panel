// Package ifupdown holds /etc/network/interfaces as data.
//
// The format is Debian's own: ifupdown is a Debian package.
//
// # WHY THE MODEL IS LINES AND NOT FIELDS
//
// The format is ifupdown's: `auto`, `iface <name> <family> <method>`, and
// an indented block of options under each. It has no schema, no check
// mode, and the set of options is open -- packages add their own, and a
// line this package has never heard of is still a line somebody's network
// depends on.
//
// So the model is the file's own lines, each either understood or carried
// through untouched in its original position. The alternative -- reading
// what we recognise into fields and rendering a fresh file from them --
// silently drops whatever we did not recognise, which is how a panel
// removes the directive that was holding the network up. That lesson came
// from the OpenBSD tree's ifconf and applies here unchanged.
//
// # THERE IS NO DRY RUN
//
// Nothing corresponds to `nft -c -f` or `dnsmasq --test`. The only way to
// find out whether an interface configuration works is to apply it, and
// the only way back from a bad one is the rollback timer or a walk to the
// machine. That is why Evaluate exists and why it says "I cannot tell"
// rather than guessing.
package ifupdown

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

// Kind is what a line was made of.
type Kind string

const (
	// KindAuto is an `auto <iface>` line.
	KindAuto Kind = "auto"
	// KindIface opens a stanza: `iface eth0 inet dhcp`.
	KindIface Kind = "iface"
	// KindOption is an indented line inside a stanza.
	KindOption Kind = "option"
	// KindComment is a comment or a blank line, kept so a rewritten file
	// still looks like the one somebody wrote.
	KindComment Kind = "comment"
	// KindOther is a line this package does not understand. Carried
	// through verbatim -- see the package note.
	KindOther Kind = "other"
)

// Line is one line of the file.
type Line struct {
	Kind Kind   `json:"kind"`
	Raw  string `json:"raw"`

	// Iface is the interface an auto or iface line names.
	Iface string `json:"iface,omitempty"`
	// Family is "inet" or "inet6"; Method is "dhcp", "static", "manual",
	// "loopback".
	Family string `json:"family,omitempty"`
	Method string `json:"method,omitempty"`

	// Key and Value are an option's two halves: "address" and
	// "192.168.50.1/24".
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
}

// File is the whole configuration.
type File struct {
	Lines []Line `json:"lines"`
}

var (
	ifaceNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@:-]{0,14}$`)
	// The methods ifupdown understands. An unknown one is not rejected --
	// it is carried as written -- but the panel will not offer it.
	knownMethods = map[string]bool{
		"dhcp": true, "static": true, "manual": true, "loopback": true,
		"ppp": true, "bootp": true,
	}
)

/* Parse reads /etc/network/interfaces.
 *
 * Everything is kept. A line that is not an auto, an iface, an option or a
 * comment becomes KindOther and is rendered back exactly as it came in,
 * in the same place.
 */
func Parse(body string) *File {
	f := &File{}
	inStanza := false

	for _, raw := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(raw)

		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			f.Lines = append(f.Lines, Line{Kind: KindComment, Raw: raw})
			continue
		}

		fields := strings.Fields(trimmed)

		switch fields[0] {
		case "auto", "allow-hotplug":
			inStanza = false
			l := Line{Kind: KindAuto, Raw: raw}
			if len(fields) > 1 {
				l.Iface = fields[1]
			}
			f.Lines = append(f.Lines, l)
			continue
		case "iface":
			inStanza = true
			l := Line{Kind: KindIface, Raw: raw}
			if len(fields) > 1 {
				l.Iface = fields[1]
			}
			if len(fields) > 2 {
				l.Family = fields[2]
			}
			if len(fields) > 3 {
				l.Method = fields[3]
			}
			f.Lines = append(f.Lines, l)
			continue
		}

		/* Indented, and inside a stanza: an option.
		 *
		 * Indentation is what ifupdown uses to group options under an
		 * iface, and a line that is not indented ends the stanza -- so a
		 * file whose indentation is inconsistent parses the way ifupdown
		 * itself would read it rather than the way somebody meant it.
		 */
		if inStanza && raw != trimmed {
			l := Line{Kind: KindOption, Raw: raw, Key: fields[0]}
			if len(fields) > 1 {
				l.Value = strings.Join(fields[1:], " ")
			}
			f.Lines = append(f.Lines, l)
			continue
		}

		inStanza = false
		f.Lines = append(f.Lines, Line{Kind: KindOther, Raw: raw})
	}

	/* A file ending in a newline splits to a trailing empty string, which
	 * would become a comment line and then a second newline on render.
	 * Dropped, so a read-modify-write does not grow a blank line each
	 * time. */
	if n := len(f.Lines); n > 0 && f.Lines[n-1].Kind == KindComment && f.Lines[n-1].Raw == "" {
		f.Lines = f.Lines[:n-1]
	}
	return f
}

// Render writes the file back out.
//
// Byte-identical to what Parse read, when nothing has been changed. That
// is worth more than it sounds: the commit path compares a candidate
// against what is installed, and a file that differed on a round trip
// would reconfigure the network on every poll.
func (f *File) Render() string {
	var b strings.Builder
	for _, l := range f.Lines {
		b.WriteString(l.Raw)
		b.WriteString("\n")
	}
	return b.String()
}

// Interface is the panel's flattened view of one stanza, for a form.
type Interface struct {
	Name    string `json:"name"`
	Auto    bool   `json:"auto"`
	Family  string `json:"family"`
	Method  string `json:"method"`
	Address string `json:"address,omitempty"`
	Netmask string `json:"netmask,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	/* DNS is a static interface's name servers, `dns-nameservers`, which
	 * openresolv's ifup hook (/etc/network/if-up.d/000resolvconf) hands to
	 * resolvconf (1.131.0, decision 176). Up to three addresses. The
	 * panel's only on a static stanza: on a DHCP one the lease brings
	 * them, and a line somebody wrote there is kept as one of theirs. */
	DNS []string `json:"dns,omitempty"`
	// Extra counts options the panel does not show. A form that hides
	// three directives should say so rather than let somebody believe
	// they are seeing the whole stanza.
	Extra int `json:"extra"`
}

// Interfaces returns the stanzas as the page sees them.
func (f *File) Interfaces() []Interface {
	var out []Interface
	autos := map[string]bool{}
	for _, l := range f.Lines {
		if l.Kind == KindAuto && l.Iface != "" {
			autos[l.Iface] = true
		}
	}

	var cur *Interface
	for _, l := range f.Lines {
		switch l.Kind {
		case KindIface:
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &Interface{
				Name: l.Iface, Family: l.Family, Method: l.Method,
				Auto: autos[l.Iface],
			}
		case KindOption:
			if cur == nil {
				continue
			}
			switch l.Key {
			case "address":
				cur.Address = l.Value
			case "netmask":
				cur.Netmask = l.Value
			case "gateway":
				cur.Gateway = l.Value
			case "dns-nameservers":
				if cur.Method == "static" {
					cur.DNS = strings.Fields(l.Value)
				} else {
					cur.Extra++
				}
			default:
				cur.Extra++
			}
		case KindOther, KindAuto:
			// A stanza ends at anything that is not one of its options.
			if cur != nil && l.Kind == KindOther {
				out = append(out, *cur)
				cur = nil
			}
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

/* SetInterface replaces one stanza, leaving everything else alone.
 *
 * The options the panel understands are rewritten; any other option in
 * that stanza is kept, in order. That is the whole point of the
 * line-based model: somebody who has a `pre-up` or a `bridge_ports` in
 * their eth1 stanza does not lose it because the panel changed an address.
 */
func (f *File) SetInterface(want Interface) error {
	if !ifaceNameRE.MatchString(want.Name) {
		return fmt.Errorf("%q is not an interface name", want.Name)
	}
	if err := validate(want); err != nil {
		return err
	}

	var out []Line
	inTarget := false
	replaced := false
	seenAuto := false

	for _, l := range f.Lines {
		// The auto line for this interface.
		if l.Kind == KindAuto && l.Iface == want.Name {
			seenAuto = true
			if want.Auto {
				out = append(out, l)
			}
			// Dropped entirely when Auto is false.
			continue
		}

		if l.Kind == KindIface && l.Iface == want.Name {
			inTarget = true
			replaced = true
			out = append(out, Line{
				Kind: KindIface, Iface: want.Name,
				Family: want.Family, Method: want.Method,
				Raw: fmt.Sprintf("iface %s %s %s", want.Name, want.Family, want.Method),
			})
			out = append(out, panelOptions(want)...)
			continue
		}

		if inTarget && l.Kind == KindOption {
			// The panel's own options are replaced above; anything else
			// is kept exactly as it was.
			switch l.Key {
			case "address", "netmask", "gateway":
				continue
			case "dns-nameservers":
				// The panel's on a static stanza; somebody's own on any other.
				if want.Method == "static" {
					continue
				}
			}
			out = append(out, l)
			continue
		}

		if inTarget && l.Kind != KindOption {
			inTarget = false
		}
		out = append(out, l)
	}

	if !replaced {
		/* A stanza that was not there is appended rather than refused:
		 * an interface the kernel has and the file does not is exactly
		 * what somebody configuring a spare port is looking at. */
		if want.Auto {
			out = append(out, Line{Kind: KindAuto, Iface: want.Name,
				Raw: "auto " + want.Name})
		}
		out = append(out, Line{
			Kind: KindIface, Iface: want.Name,
			Family: want.Family, Method: want.Method,
			Raw: fmt.Sprintf("iface %s %s %s", want.Name, want.Family, want.Method),
		})
		out = append(out, panelOptions(want)...)
	} else if want.Auto && !seenAuto {
		// Turned on for a stanza that had none: the auto line goes
		// immediately before its iface line, which is the convention and
		// where somebody reading the file would look for it.
		var withAuto []Line
		for _, l := range out {
			if l.Kind == KindIface && l.Iface == want.Name {
				withAuto = append(withAuto, Line{Kind: KindAuto,
					Iface: want.Name, Raw: "auto " + want.Name})
			}
			withAuto = append(withAuto, l)
		}
		out = withAuto
	}

	f.Lines = out
	return nil
}

func panelOptions(i Interface) []Line {
	var out []Line
	if i.Method != "static" {
		// address, netmask and gateway mean nothing to dhcp or manual,
		// and writing them would be noise ifupdown ignores.
		return out
	}
	add := func(k, v string) {
		if v == "" {
			return
		}
		out = append(out, Line{Kind: KindOption, Key: k, Value: v,
			Raw: "\t" + k + " " + v})
	}
	add("address", i.Address)
	add("netmask", i.Netmask)
	add("gateway", i.Gateway)
	add("dns-nameservers", strings.Join(i.DNS, " "))
	return out
}

func validate(i Interface) error {
	if i.Family != "inet" && i.Family != "inet6" {
		return fmt.Errorf("family must be inet or inet6")
	}
	if !knownMethods[i.Method] {
		return fmt.Errorf("%q is not a method this panel writes", i.Method)
	}
	if i.Method != "static" {
		return nil
	}
	if i.Address == "" {
		return fmt.Errorf("a static interface needs an address")
	}
	/* Either form: ifupdown takes `address 10.0.0.1` with a separate
	 * `netmask`, or `address 10.0.0.1/24` on its own. Both are current
	 * and a person will type whichever they know. */
	if strings.Contains(i.Address, "/") {
		if _, _, err := net.ParseCIDR(i.Address); err != nil {
			return fmt.Errorf("the address is not an address with a prefix")
		}
	} else {
		if net.ParseIP(i.Address) == nil {
			return fmt.Errorf("the address is not an address")
		}
		if i.Netmask == "" {
			return fmt.Errorf("an address without a prefix needs a netmask")
		}
		if net.ParseIP(i.Netmask) == nil {
			return fmt.Errorf("the netmask is not an address")
		}
	}
	if i.Gateway != "" && net.ParseIP(i.Gateway) == nil {
		return fmt.Errorf("the gateway is not an address")
	}
	if len(i.DNS) > 3 {
		return fmt.Errorf("three DNS servers at most")
	}
	for _, d := range i.DNS {
		if net.ParseIP(d) == nil {
			return fmt.Errorf("the DNS server %q is not an address", d)
		}
	}
	return nil
}

/* Decision is what a candidate configuration would do to the person
 * asking for it.
 *
 * The shape follows the firewall's, including Certain -- and here the
 * honest answer is "I cannot tell" far more often. An interface
 * configuration does not contain its whole effect: a DHCP address is not
 * known until the lease arrives, a route may come from somewhere else
 * entirely, and an option this package carried through untouched could add
 * an address it never read.
 *
 * Saying so is worth more than a confident guess. The rollback timer is
 * what actually protects somebody here; this is what lets the drawer warn
 * them first.
 */
type Decision struct {
	// Strands is true when the caller's own address would stop being
	// reachable on this machine.
	Strands bool `json:"strands"`
	// Certain is false when the answer is a guess -- which it usually is.
	Certain bool   `json:"certain"`
	Why     string `json:"why"`
}

/* Evaluate asks whether a candidate would cut off the caller.
 *
 * remoteAddr is where the request came from. An empty one makes the answer
 * uncertain by definition: the commit path treats "cannot tell" as
 * allowed, because refusing every change from a caller whose address is
 * unknown would make the panel unusable over a unix socket.
 */
func (f *File) Evaluate(remoteAddr string) Decision {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return Decision{Certain: false,
			Why: "the panel does not know which address this request came from"}
	}
	if ip.IsLoopback() {
		return Decision{Certain: true,
			Why: "this request came from the machine itself, which no interface change can cut off"}
	}

	/* Does any static address in the candidate still cover the caller?
	 *
	 * Only static ones can be checked. A DHCP interface has no address in
	 * the file, so a configuration that is entirely DHCP is one this
	 * cannot judge at all -- which is the common case and the reason
	 * Certain exists.
	 */
	sawStatic := false
	sawDHCP := false
	var cur *Interface
	ifaces := f.Interfaces()
	for i := range ifaces {
		cur = &ifaces[i]
		switch cur.Method {
		case "static":
			sawStatic = true
			if covers(cur.Address, cur.Netmask, ip) {
				return Decision{Certain: true,
					Why: "the caller's address is still on " + cur.Name}
			}
		case "dhcp", "bootp", "ppp":
			sawDHCP = true
		}
	}

	if sawDHCP {
		return Decision{Certain: false,
			Why: "an interface takes its address from DHCP, so what it will " +
				"be reachable on is not in this file"}
	}
	if !sawStatic {
		return Decision{Certain: false,
			Why: "no interface in this configuration has an address the panel can read"}
	}
	return Decision{Strands: true, Certain: true,
		Why: "no interface in this configuration would be reachable from " + host}
}

// covers reports whether an address-and-netmask pair contains an address.
func covers(address, netmask string, ip net.IP) bool {
	if address == "" {
		return false
	}
	if strings.Contains(address, "/") {
		_, netw, err := net.ParseCIDR(address)
		if err != nil {
			return false
		}
		return netw.Contains(ip)
	}
	a := net.ParseIP(address)
	m := net.ParseIP(netmask)
	if a == nil || m == nil {
		return false
	}
	a4, m4, ip4 := a.To4(), m.To4(), ip.To4()
	if a4 == nil || m4 == nil || ip4 == nil {
		return false
	}
	netw := net.IPNet{IP: a4.Mask(net.IPMask(m4)), Mask: net.IPMask(m4)}
	return netw.Contains(ip4)
}

/* autoNames is every interface an auto or allow-hotplug line names:
 * "auto lo eth1" is eth1's too. */
func autoNames(l Line) []string {
	f := strings.Fields(l.Raw)
	if len(f) < 2 {
		return nil
	}
	return f[1:]
}

func namesIface(l Line, name string) bool {
	if l.Kind != KindAuto {
		return false
	}
	for _, n := range autoNames(l) {
		if n == name {
			return true
		}
	}
	return false
}

/* Stanza is every line of the file about one interface: its auto and
 * allow-hotplug lines (just its own name, from a line naming several), its
 * iface lines and their options (1.97.0). Empty when the file does not
 * mention it. */
func (f *File) Stanza(name string) []Line {
	var out []Line
	in := false
	for _, l := range f.Lines {
		switch {
		case namesIface(l, name):
			if len(autoNames(l)) > 1 {
				kw := strings.Fields(l.Raw)[0]
				l = Line{Kind: KindAuto, Iface: name, Raw: kw + " " + name}
			}
			out = append(out, l)
			in = false
		case l.Kind == KindIface:
			in = l.Iface == name
			if in {
				out = append(out, l)
			}
		case l.Kind == KindOption && in:
			out = append(out, l)
		case l.Kind != KindOption:
			in = false
		}
	}
	return out
}

/* ReplaceStanza puts lines in place of everything the file says about one
 * interface (1.97.0): where its first line was, or at the end when the file
 * did not mention it. No lines removes it. An auto line naming others too
 * keeps them. Used to put an interface back exactly as it was, leaving
 * every other stanza as it is now. */
func (f *File) ReplaceStanza(name string, lines []Line) {
	var out []Line
	in, placed := false, false
	place := func() {
		if !placed {
			out = append(out, lines...)
			placed = true
		}
	}
	for _, l := range f.Lines {
		switch {
		case namesIface(l, name):
			place()
			in = false
			if names := autoNames(l); len(names) > 1 {
				kw := strings.Fields(l.Raw)[0]
				var rest []string
				for _, n := range names {
					if n != name {
						rest = append(rest, n)
					}
				}
				out = append(out, Line{Kind: KindAuto, Iface: rest[0], Raw: kw + " " + strings.Join(rest, " ")})
			}
			continue
		case l.Kind == KindIface:
			in = l.Iface == name
			if in {
				place()
				continue
			}
		case l.Kind == KindOption && in:
			continue
		case l.Kind != KindOption:
			in = false
		}
		out = append(out, l)
	}
	if !placed && len(lines) > 0 {
		if n := len(out); n > 0 && strings.TrimSpace(out[n-1].Raw) != "" {
			out = append(out, Line{Kind: KindComment, Raw: ""})
		}
		out = append(out, lines...)
	}
	f.Lines = out
}
