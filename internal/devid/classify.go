package devid

import (
	"regexp"
	"strings"
)

/* Classify guesses what kind of device this is, and says from what.
 *
 * Strongest signal first:
 *
 *  1. The DHCP vendor class. Sent deliberately by the client software to
 *     say what it is: Windows sends "MSFT 5.0", Android "android-dhcp-<v>",
 *     BusyBox's udhcpc "udhcp <v>", dhcpcd its own version and platform.
 *  2. The hostname, where the platform's default names give it away:
 *     DESKTOP-XXXXXXX is a Windows install, iPhone/iPad are what Apple
 *     names them, HPxxxxxx is an HP printer's factory name.
 *  3. The order of the options requested. Apple's clients ask for
 *     1,121,3,6,15,(108,114,)119,252 and nobody else does.
 *  4. The maker, for makers that only make one kind of thing
 *     (Raspberry Pi, Espressif).
 *
 * Deliberately short. A list of every fingerprint ever recorded gets
 * specific answers wrong with confidence; this gets broad answers right,
 * and says "unknown" -- an empty Kind -- rather than guessing further.
 * Rules measured against real clients are marked so.
 */
func Classify(s Seen, maker string) (kind, basis string) {
	if k := byVendor(s.Vendor); k != "" {
		return k, "DHCP vendor class " + quote(s.Vendor)
	}
	if k := byHostname(s.Hostname); k != "" {
		return k, "its name, " + quote(s.Hostname)
	}
	if k := byOptions(s.Options); k != "" {
		return k, "how it asks for an address"
	}
	if k := byMaker(maker); k != "" {
		return k, "the maker of its network card"
	}
	return "", ""
}

func quote(s string) string {
	if len(s) > 40 {
		s = s[:40] + "…"
	}
	return "\"" + s + "\""
}

var (
	// android-dhcp-14, android-dhcp-9.0
	androidRE = regexp.MustCompile(`^android-dhcp-(\d+)`)
	// dhcpcd-10.0.6:Linux-6.1.21-v8+:aarch64:BCM2835 -- dhcpcd's own
	// vendor class: version, kernel, machine, and hardware on a Pi.
	dhcpcdRE = regexp.MustCompile(`^dhcpcd-[0-9.]+:([A-Za-z]+)`)
)

func byVendor(v string) string {
	v = strings.TrimSpace(v)
	lv := strings.ToLower(v)
	switch {
	case v == "":
		return ""
	case strings.HasPrefix(v, "MSFT"):
		return "Windows PC"
	case androidRE.MatchString(lv):
		return "Android phone or tablet"
	case strings.HasPrefix(lv, "dhcpcd-"):
		// Measured: Raspberry Pi OS sends the SoC as the last field.
		if strings.Contains(v, "BCM27") || strings.Contains(v, "BCM28") {
			return "Raspberry Pi"
		}
		if m := dhcpcdRE.FindStringSubmatch(v); m != nil && strings.EqualFold(m[1], "NetBSD") {
			return "NetBSD machine"
		}
		return "Linux machine"
	case strings.HasPrefix(lv, "udhcp"):
		// Measured: busybox udhcpc sends "udhcp 1.36.1".
		return "Embedded Linux device"
	case strings.HasPrefix(v, "PXEClient"):
		return "Machine booting from the network"
	case strings.Contains(lv, "jetdirect") || strings.HasPrefix(lv, "hewlett-packard"):
		return "HP printer"
	case strings.HasPrefix(lv, "cisco"):
		return "Cisco device"
	case strings.HasPrefix(lv, "yealink") || strings.HasPrefix(lv, "polycom"):
		return "IP phone"
	case strings.HasPrefix(lv, "ubnt") || strings.HasPrefix(lv, "ubiquiti"):
		return "Ubiquiti device"
	case strings.HasPrefix(lv, "aruba"):
		return "Aruba access point"
	case strings.HasPrefix(lv, "sony") && strings.Contains(lv, "playstation"):
		return "PlayStation"
	}
	return ""
}

var hostnameRules = []struct {
	re   *regexp.Regexp
	kind string
}{
	{regexp.MustCompile(`(?i)^(desktop|laptop)-[0-9a-z]{7}$`), "Windows PC"},
	{regexp.MustCompile(`(?i)iphone`), "iPhone"},
	{regexp.MustCompile(`(?i)ipad`), "iPad"},
	{regexp.MustCompile(`(?i)(macbook|imac|mac-?mini|mac-?pro|mac-?studio)`), "Mac"},
	{regexp.MustCompile(`(?i)apple-?tv`), "Apple TV"},
	{regexp.MustCompile(`(?i)^(android|galaxy|pixel|oneplus|redmi|xiaomi|huawei)[-_]`), "Android phone or tablet"},
	{regexp.MustCompile(`(?i)^raspberrypi`), "Raspberry Pi"},
	{regexp.MustCompile(`(?i)^(esp[-_]|esp32|esp8266|espressif)`), "ESP32/ESP8266 gadget"},
	{regexp.MustCompile(`(?i)^(shelly|tasmota|sonoff)`), "Smart-home gadget"},
	{regexp.MustCompile(`(?i)^chromecast`), "Chromecast"},
	{regexp.MustCompile(`(?i)^(google-home|google-nest|nest-)`), "Google/Nest speaker or display"},
	{regexp.MustCompile(`(?i)^(amazon-|echo-?(dot|show|studio|pop))`), "Amazon Echo or Fire device"},
	{regexp.MustCompile(`(?i)^(roku)`), "Roku"},
	{regexp.MustCompile(`(?i)^(lgwebostv|samsung-?tv|bravia|\[tv\])`), "Smart TV"},
	{regexp.MustCompile(`(?i)^(ps4|ps5|playstation)`), "PlayStation"},
	{regexp.MustCompile(`(?i)^(xbox)`), "Xbox"},
	{regexp.MustCompile(`(?i)^nintendo`), "Nintendo Switch"},
	// HP's factory name is HP plus the last six hex digits of the MAC;
	// Brother's is BRN/BRW plus the MAC; Epson and Canon use their names.
	{regexp.MustCompile(`^HP[0-9A-F]{6}$`), "HP printer"},
	{regexp.MustCompile(`^BR[NW][0-9A-F]{12}$`), "Brother printer"},
	{regexp.MustCompile(`(?i)^(epson|canon|kyocera|lexmark|xerox)`), "Printer"},
	{regexp.MustCompile(`(?i)^(synology|diskstation|qnap|nas-)`), "NAS"},
}

func byHostname(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	for _, r := range hostnameRules {
		if r.re.MatchString(h) {
			return r.kind
		}
	}
	return ""
}

func byOptions(o string) string {
	if o == "" {
		return ""
	}
	/* Apple: macOS and iOS both begin 1,121,3,6,15 and ask for 252 (proxy
	 * autodiscovery) -- recent versions add 108 (IPv6-only preferred) and
	 * 114 (captive portal) before 119. Which of the two it is cannot be
	 * told from DHCP; the hostname above usually can. */
	if strings.HasPrefix(o, "1,121,3,6,15,") && hasOption(o, "252") {
		return "Apple device"
	}
	/* Linux's two common clients, measured on the veth lab: ISC dhclient
	 * (what ifupdown and older NetworkManager run) asks
	 * 1,28,2,3,15,6,119,12,44,47,26,121,42; dhcpcd 10, which sends no
	 * vendor class by default, asks 1,121,3,6,12,15,26,28,33,51,54,58,59,119.
	 *
	 * Only the first nine of dhcpcd's are matched (1.91.9). 1.91.8 matched
	 * thirteen, from the one version on the lab, and the operator's laptop
	 * -- Ubuntu's dhcpcd 10.3.0 -- asked 1,121,3,6,12,15,26,28,33,42,54,119:
	 * the same start, a different tail, and no match. The start is still
	 * distinctive: Apple's differs at the fifth option.
	 * Android also runs dhcpcd-derived code, but says so in its vendor
	 * class, which is checked first. */
	if strings.HasPrefix(o, "1,28,2,3,15,6,119,12") ||
		strings.HasPrefix(o, "1,121,3,6,12,15,26,28,33,") {
		return "Linux machine"
	}
	return ""
}

func hasOption(list, opt string) bool {
	for _, f := range strings.Split(list, ",") {
		if f == opt {
			return true
		}
	}
	return false
}

func byMaker(m string) string {
	lm := strings.ToLower(m)
	switch {
	case strings.HasPrefix(lm, "raspberry pi"):
		return "Raspberry Pi"
	case strings.HasPrefix(lm, "espressif"):
		return "ESP32/ESP8266 gadget"
	case strings.HasPrefix(lm, "sonos"):
		return "Sonos speaker"
	case strings.HasPrefix(lm, "nintendo"):
		return "Nintendo device"
	}
	return ""
}
