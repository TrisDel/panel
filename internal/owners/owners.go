/* Package owners says who holds an internet address: the network it is
 * announced from, the organisation behind that network, and its country
 * (1.156.0; design/appliances.md, decision 265, the operator's choice of
 * "the owner database").
 *
 * "142.250.74.110" says nothing; "Google, in the United States" says a
 * great deal, and is what the Network page shows for a far end no device
 * looked up by name. The list is iptoasn.com's ip2asn-combined: every
 * announced range, IPv4 and IPv6, with its AS number, country and the AS's
 * description, in the public domain, rebuilt hourly there and fetched here
 * once a week, like the blocklists (Refresh). About seven megabytes
 * compressed; read into memory as sorted ranges (Table), looked up by
 * binary search.
 *
 *	1.0.0.0	1.0.0.255	13335	US	CLOUDFLARENET
 *
 * Nothing about this house leaves it to answer: the list is downloaded
 * whole and asked here. */
package owners

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// URL is where the list comes from.
const URL = "https://iptoasn.com/data/ip2asn-combined.tsv.gz"

// Refresh is how often it is fetched again; a failed fetch is tried again after RetryAfter.
const (
	Refresh    = 7 * 24 * time.Hour
	RetryAfter = 24 * time.Hour
)

// MaxBytes caps the download: today's is about seven megabytes.
const MaxBytes = 64 << 20

// Owner is who holds an address.
type Owner struct {
	ASN     int    `json:"asn"`
	Name    string `json:"name"`    // the AS's description, as the list has it
	Country string `json:"country"` // two letters, "" when the list has none
}

type span4 struct {
	lo, hi uint32
	who    int32 // index into Table.owners
}

/* span6 holds its bounds as two 64-bit halves each (1.189.0): 36 bytes a
 * range where two netip.Addr were 56, over a couple of hundred thousand
 * IPv6 ranges. */
type span6 struct {
	lo, hi u128
	who    int32
}

// u128 is an IPv6 address as two halves, the high one first: compared in that order.
type u128 [2]uint64

func u128Of(a netip.Addr) u128 {
	b := a.As16()
	return u128{binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])}
}

func (x u128) less(y u128) bool { return x[0] < y[0] || (x[0] == y[0] && x[1] < y[1]) }

// Table is the list, ready to ask.
type Table struct {
	v4     []span4
	v6     []span6
	owners []Owner
}

// Len is how many ranges it holds.
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	return len(t.v4) + len(t.v6)
}

// Lookup is who holds a, if the list says.
func (t *Table) Lookup(a netip.Addr) (Owner, bool) {
	if t == nil || !a.IsValid() {
		return Owner{}, false
	}
	a = a.Unmap()
	if a.Is4() {
		b := a.As4()
		v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		i := sort.Search(len(t.v4), func(i int) bool { return t.v4[i].hi >= v })
		if i < len(t.v4) && t.v4[i].lo <= v {
			return t.owners[t.v4[i].who], true
		}
		return Owner{}, false
	}
	v := u128Of(a)
	i := sort.Search(len(t.v6), func(i int) bool { return !t.v6[i].hi.less(v) })
	if i < len(t.v6) && !v.less(t.v6[i].lo) {
		return t.owners[t.v6[i].who], true
	}
	return Owner{}, false
}

/* Parse reads the list (uncompressed): five tab-separated fields a line.
 * A range announced by nobody (AS 0, "Not routed") is left out -- that is
 * not an owner. Lines that do not read are skipped; a list with none that
 * do is an error, so a page of HTML served in its place is never taken
 * for an empty internet. */
func Parse(r io.Reader) (*Table, error) {
	t := &Table{}
	byKey := map[string]int32{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	read := 0
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 5 {
			continue
		}
		asn, err := strconv.Atoi(f[2])
		if err != nil || asn == 0 {
			continue
		}
		lo, err1 := netip.ParseAddr(f[0])
		hi, err2 := netip.ParseAddr(f[1])
		if err1 != nil || err2 != nil || lo.Is4() != hi.Is4() || hi.Less(lo) {
			continue
		}
		cc := strings.TrimSpace(f[3])
		if cc == "None" || len(cc) != 2 {
			cc = ""
		}
		name := strings.TrimSpace(f[4])
		key := f[2] + "\x00" + cc + "\x00" + name
		who, ok := byKey[key]
		if !ok {
			who = int32(len(t.owners))
			/* Copies (1.189.0): slices of the line kept the whole line for
			 * as long as the table lived. */
			t.owners = append(t.owners, Owner{ASN: asn, Name: strings.Clone(name), Country: strings.Clone(cc)})
			byKey[key] = who
		}
		if lo.Is4() {
			a, b := lo.As4(), hi.As4()
			t.v4 = append(t.v4, span4{
				lo: uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3]),
				hi: uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]), who: who})
		} else {
			t.v6 = append(t.v6, span6{lo: u128Of(lo), hi: u128Of(hi), who: who})
		}
		read++
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if read == 0 {
		return nil, errors.New("the owner list has no ranges in it")
	}
	sort.Slice(t.v4, func(i, j int) bool { return t.v4[i].lo < t.v4[j].lo })
	sort.Slice(t.v6, func(i, j int) bool { return t.v6[i].lo.less(t.v6[j].lo) })
	/* Each to its exact size (1.189.0): grown by append, they kept up to
	 * twice what they hold for as long as the table lived. */
	t.v4 = append([]span4(nil), t.v4...)
	t.v6 = append([]span6(nil), t.v6...)
	t.owners = append([]Owner(nil), t.owners...)
	return t, nil
}

// Load reads the list from a gzip file, as it is downloaded and kept.
func Load(path string) (*Table, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("the owner list is not a gzip file: %w", err)
	}
	defer z.Close()
	return Parse(z)
}

/* Short is an owner's name as a person reads it. The list has the AS's
 * description, which is often a handle and a company: "GOOGLE - Google
 * LLC", "NETFLIX-ASN", "AMAZON-02". The company where it is given; a
 * handle without its -ASN or number otherwise. */
func Short(o Owner) string {
	n := strings.TrimSpace(o.Name)
	if i := strings.Index(n, " - "); i >= 0 && i+3 < len(n) {
		n = strings.TrimSpace(n[i+3:])
	}
	n = strings.TrimSuffix(n, ",")
	for _, cut := range []string{", Inc.", " Inc.", ", Inc", " LLC", " Ltd.", " Ltd", " B.V.", " GmbH", " AB", " S.A.", " Limited", " Corporation"} {
		n = strings.TrimSuffix(n, cut)
	}
	if strings.ToUpper(n) == n {
		for _, cut := range []string{"-ASN", "-AS", "-NET", "-01", "-02", "-03"} {
			n = strings.TrimSuffix(n, cut)
		}
		n = strings.TrimSpace(strings.ReplaceAll(n, "-", " "))
		if len(n) > 3 {
			n = titled(n)
		}
	}
	if n == "" {
		return "AS " + strconv.Itoa(o.ASN)
	}
	return n
}

func titled(s string) string {
	w := strings.Fields(strings.ToLower(s))
	for i, x := range w {
		w[i] = strings.ToUpper(x[:1]) + x[1:]
	}
	return strings.Join(w, " ")
}

// Countries the page names rather than abbreviates; the rest are their two letters.
var countries = map[string]string{
	"NL": "the Netherlands", "BE": "Belgium", "DE": "Germany", "FR": "France", "GB": "the United Kingdom",
	"IE": "Ireland", "US": "the United States", "CA": "Canada", "SE": "Sweden", "NO": "Norway", "DK": "Denmark",
	"FI": "Finland", "ES": "Spain", "IT": "Italy", "PT": "Portugal", "PL": "Poland", "CH": "Switzerland",
	"AT": "Austria", "LU": "Luxembourg", "CZ": "Czechia", "RU": "Russia", "UA": "Ukraine", "CN": "China",
	"JP": "Japan", "KR": "South Korea", "SG": "Singapore", "HK": "Hong Kong", "IN": "India", "AU": "Australia",
	"BR": "Brazil", "TR": "T\u00fcrkiye", "IL": "Israel", "ZA": "South Africa", "TW": "Taiwan",
}

// Country is a country as the page says it: "the Netherlands", or its two letters.
func Country(cc string) string {
	if n, ok := countries[strings.ToUpper(cc)]; ok {
		return n
	}
	return strings.ToUpper(cc)
}
