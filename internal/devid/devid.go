/* Package devid says what a device on the LAN probably is.
 *
 * Three passive signals, none of which sends anything to the device:
 *
 *   - the maker, from the first half of its MAC address, looked up in the
 *     IEEE registry Debian ships as `ieee-data`;
 *
 *   - what it said about itself when it asked for an address -- the DHCP
 *     vendor class ("MSFT 5.0", "android-dhcp-14", "udhcp 1.36.1"), its
 *     hostname, and the list of options it asked for, whose order is
 *     characteristic of the client software. dnsmasq hands those to
 *     panel-dhcp-device on every lease, which writes them to a file per
 *     MAC (see scripts/panel-dhcp-device);
 *
 *   - its hostname as it appears in the lease file.
 *
 * Everything here is a GUESS and is presented as one: every answer carries
 * the signal it came from, so the page can say "from its DHCP request"
 * rather than stating a fact. A device can claim anything about itself.
 * Nothing here is used for a decision -- no rule, no permission -- only
 * for display.
 */
package devid

import (
	"bufio"
	"encoding/csv"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Identity is what the panel shows under a device's name.
type Identity struct {
	// Maker is the organisation the MAC's prefix is registered to,
	// shortened ("Apple", not "Apple, Inc."). Empty when unknown or when
	// the address is randomised.
	Maker string `json:"maker,omitempty"`
	// PrivateMAC is a locally administered address: most phones and
	// laptops now use a random one per network, so it names no maker.
	PrivateMAC bool `json:"private_mac,omitempty"`
	// Kind is the guess: "Windows PC", "Android phone or tablet".
	Kind string `json:"kind,omitempty"`
	// Basis is which signal Kind came from, for the page to show.
	Basis string `json:"kind_basis,omitempty"`
}

// Empty reports whether there is nothing to show.
func (i Identity) Empty() bool {
	return i.Maker == "" && !i.PrivateMAC && i.Kind == ""
}

// Seen is what a device said in its most recent DHCP request.
type Seen struct {
	Options  string // "1,121,3,6,15,119,252" -- option 55, in order
	Vendor   string // option 60
	Hostname string // option 12
	When     time.Time
}

// DefaultSeenDir is where panel-dhcp-device writes. Beside dnsmasq's own
// lease file, because dnsmasq's account cannot enter /var/db/panel and the
// modules that read this already read /var/lib/misc.
const DefaultSeenDir = "/var/lib/misc/panel-devices"

// DefaultOUIDir is Debian's ieee-data.
const DefaultOUIDir = "/usr/share/ieee-data"

// Identifier answers for one machine. Safe for concurrent use.
type Identifier struct {
	OUIDir  string
	SeenDir string

	once sync.Once
	reg  registry
}

/* registry is the IEEE's list, held small (1.189.0): a prefix as a number,
 * with its length, to an index into the makers' names, each name once.
 * It was a map of strings to strings, and every one of Apple's thousand
 * prefixes carried its own "Apple" -- 5 to 8 MB, in the net module and the
 * DHCP module both. */
type registry struct {
	at    map[uint64]int32 // prefixKey(digits, value) -> index into names
	names []string
}

// prefixKey is a prefix of n hex digits with value v, kept apart from the same value at another length.
func prefixKey(n int, v uint64) uint64 { return uint64(n)<<40 | v }

// hexValue is the value of hex digits, and whether they all were.
func hexValue(s []byte) (uint64, bool) {
	var v uint64
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			v = v<<4 | uint64(c-'0')
		case c >= 'a' && c <= 'f':
			v = v<<4 | uint64(c-'a'+10)
		case c >= 'A' && c <= 'F':
			v = v<<4 | uint64(c-'A'+10)
		default:
			return 0, false
		}
	}
	return v, true
}

// New returns an Identifier reading the standard locations.
func New() *Identifier {
	return &Identifier{OUIDir: DefaultOUIDir, SeenDir: DefaultSeenDir}
}

// Identify combines every signal for one device. hostname is the lease
// file's, used when the device's own record has none.
func (id *Identifier) Identify(mac, hostname string) Identity {
	var out Identity
	mac = strings.ToLower(strings.TrimSpace(mac))
	if IsPrivateMAC(mac) {
		out.PrivateMAC = true
	} else {
		out.Maker = id.Maker(mac)
	}
	seen, _ := ReadSeen(id.SeenDir, mac)
	if seen.Hostname == "" {
		seen.Hostname = hostname
	}
	out.Kind, out.Basis = Classify(seen, out.Maker)
	/* QEMU and KVM make up addresses in 52:54:00, a locally administered
	 * range, so there is no maker -- but the range itself says what it is,
	 * and a test bench is exactly where somebody reads this table.
	 *
	 * An INTERFACE, not "a virtual machine" (1.91.9): libvirt gives its
	 * host-side bridges addresses from the same range, and on the
	 * operator's bench the row labelled "Virtual machine" was the laptop's
	 * own virbr50. */
	if out.Kind == "" && strings.HasPrefix(mac, "52:54:00:") {
		out.Kind, out.Basis = "QEMU/KVM virtual interface",
			"its address, in the range QEMU, KVM and libvirt make up addresses in"
	}
	return out
}

/* IsPrivateMAC is the locally-administered bit: the second-lowest bit of
 * the first octet. Set on the random addresses iOS, Android, Windows and
 * macOS use per network, and on virtual machines' made-up ones -- neither
 * of which has a maker to look up. */
func IsPrivateMAC(mac string) bool {
	if len(mac) < 2 {
		return false
	}
	b, err := strconv.ParseUint(mac[:2], 16, 8)
	return err == nil && b&0x02 != 0
}

// Maker looks the MAC's prefix up in the IEEE registry, longest
// registration first (MA-S 36 bits, MA-M 28, MA-L 24).
//
// It runs for every device on every pulse, so it makes no strings: the
// address's digits are read in place, separators (":", "-", ".") skipped.
func (id *Identifier) Maker(mac string) string {
	id.once.Do(id.load)
	var hex [12]byte
	n := 0
	for i := 0; i < len(mac); i++ {
		switch c := mac[i]; c {
		case ':', '-', '.':
		default:
			if n == len(hex) {
				return ""
			}
			hex[n] = c
			n++
		}
	}
	if n != len(hex) {
		return ""
	}
	for _, d := range []int{9, 7, 6} {
		if v, ok := hexValue(hex[:d]); ok {
			if i, ok := id.reg.at[prefixKey(d, v)]; ok {
				return id.reg.names[i]
			}
		}
	}
	return ""
}

func (id *Identifier) load() {
	into := map[string]string{}
	// oui.csv is MA-L (24-bit), mam.csv MA-M (28), oui36.csv MA-S (36).
	for _, f := range []string{"oui.csv", "mam.csv", "oui36.csv"} {
		fh, err := os.Open(filepath.Join(id.OUIDir, f))
		if err != nil {
			continue
		}
		readRegistry(fh, into)
		fh.Close()
	}
	id.reg = compact(into)
}

// compact is the registry read as strings, made small: see registry.
func compact(in map[string]string) registry {
	r := registry{at: make(map[uint64]int32, len(in))}
	index := map[string]int32{}
	for prefix, name := range in {
		v, ok := hexValue([]byte(prefix))
		if !ok {
			continue
		}
		i, had := index[name]
		if !had {
			i = int32(len(r.names))
			r.names = append(r.names, strings.Clone(name))
			index[name] = i
		}
		r.at[prefixKey(len(prefix), v)] = i
	}
	r.names = append([]string(nil), r.names...)
	return r
}

func readRegistry(r io.Reader, into map[string]string) {
	cr := csv.NewReader(bufio.NewReader(r))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return
		}
		if err != nil || len(rec) < 3 || rec[0] == "Registry" {
			continue
		}
		prefix := strings.ToUpper(strings.TrimSpace(rec[1]))
		if n := len(prefix); n != 6 && n != 7 && n != 9 {
			continue
		}
		// "Private" is the registry's word for a registrant who paid to
		// stay anonymous, not a company.
		if name := ShortMaker(rec[2]); name != "" && !strings.EqualFold(name, "private") {
			into[prefix] = name
		}
	}
}

var corpSuffix = regexp.MustCompile(`(?i)[\s,.]+(inc|incorporated|corp|corporation|co|company|ltd|limited|llc|l\.l\.c|gmbh|ag|s\.?a|s\.?p\.?a|b\.?v|n\.?v|oy|ab|as|a/s|kg|plc|pte|pty|srl|s\.r\.l|sas|kk|co\.,?\s*ltd|technology|technologies|electronics)\.?$`)

/* ShortMaker trims what a registry entry says into what a person calls
 * the company: "Apple, Inc." -> "Apple", "Samsung Electronics Co.,Ltd" ->
 * "Samsung", "TP-LINK TECHNOLOGIES CO.,LTD." -> "TP-Link".
 *
 * Corporate forms come off the end repeatedly, then a name in capitals is
 * given ordinary case -- the registry's capitals are how it was typed in,
 * not how anybody writes it -- keeping short words like "HP" or "AVM". */
func ShortMaker(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	for {
		t := strings.TrimRight(corpSuffix.ReplaceAllString(s, ""), " ,.")
		if t == s || t == "" {
			break
		}
		s = t
	}
	if s != strings.ToUpper(s) {
		return s
	}
	words := strings.Fields(s)
	for i, w := range words {
		// Per part of a hyphenated name, so TP-LINK becomes TP-Link.
		parts := strings.Split(w, "-")
		for j, p := range parts {
			if len(p) > 3 {
				parts[j] = titleWord(p)
			}
		}
		words[i] = strings.Join(parts, "-")
	}
	return strings.Join(words, " ")
}

func titleWord(w string) string {
	var b strings.Builder
	up := true
	for _, r := range strings.ToLower(w) {
		if up && r >= 'a' && r <= 'z' {
			b.WriteRune(r - 32)
		} else {
			b.WriteRune(r)
		}
		up = r == '-' || r == '/' || r == '.'
	}
	return b.String()
}

// SeenFile is the record's name for a MAC: colons are not welcome in
// every tool that might look at the directory.
func SeenFile(mac string) string {
	return strings.ReplaceAll(strings.ToLower(mac), ":", "-")
}

var macRE = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// ReadSeen reads panel-dhcp-device's record for a MAC. A missing record
// is not an error worth reporting -- most devices appear before the first
// lease after an upgrade -- so it returns an empty Seen and the error.
func ReadSeen(dir, mac string) (Seen, error) {
	var s Seen
	mac = strings.ToLower(mac)
	if !macRE.MatchString(mac) {
		return s, os.ErrInvalid
	}
	b, err := os.ReadFile(filepath.Join(dir, SeenFile(mac)))
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "options":
			s.Options = v
		case "vendor":
			s.Vendor = v
		case "hostname":
			s.Hostname = v
		case "seen":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				s.When = time.Unix(n, 0)
			}
		}
	}
	return s, nil
}
