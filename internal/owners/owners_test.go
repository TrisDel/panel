package owners

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sample = "1.0.0.0\t1.0.0.255\t13335\tUS\tCLOUDFLARENET\n" +
	"1.0.1.0\t1.0.3.255\t0\tNone\tNot routed\n" +
	"8.8.8.0\t8.8.8.255\t15169\tUS\tGOOGLE - Google LLC\n" +
	"142.250.0.0\t142.250.255.255\t15169\tUS\tGOOGLE - Google LLC\n" +
	"185.199.108.0\t185.199.111.255\t60068\tNL\tCDN77 - Datacamp Limited\n" +
	"2a00:1450::\t2a00:1450:ffff:ffff:ffff:ffff:ffff:ffff\t15169\tUS\tGOOGLE - Google LLC\n" +
	"garbage line\n" +
	"9.9.9.0\t9.9.9.255\tx\tUS\tbroken\n"

func TestOwnersAreFoundByRange(t *testing.T) {
	tab, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if tab.Len() != 5 {
		t.Errorf("%d ranges", tab.Len())
	}
	for addr, want := range map[string]string{
		"1.0.0.1": "CLOUDFLARENET/13335/US", "8.8.8.8": "GOOGLE - Google LLC/15169/US",
		"142.250.74.110": "GOOGLE - Google LLC/15169/US", "185.199.108.10": "CDN77 - Datacamp Limited/60068/NL",
		"2a00:1450:4001:82a::200e": "GOOGLE - Google LLC/15169/US", "::ffff:8.8.8.8": "GOOGLE - Google LLC/15169/US",
		"1.0.2.1": "", "8.8.9.1": "", "0.0.0.1": "", "255.255.255.255": "", "2001:db8::1": "",
	} {
		o, ok := tab.Lookup(netip.MustParseAddr(addr))
		got := ""
		if ok {
			got = o.Name + "/" + strconv.Itoa(o.ASN) + "/" + o.Country
		}
		if got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
	if _, err := Parse(strings.NewReader("<html>moved</html>\n")); err == nil {
		t.Error("a page with no ranges was read as a list")
	}
	var none *Table
	if _, ok := none.Lookup(netip.MustParseAddr("8.8.8.8")); ok || none.Len() != 0 {
		t.Error("no list answered")
	}
}

func TestOwnersAreNamedAsAPersonReadsThem(t *testing.T) {
	for in, want := range map[string]string{
		"GOOGLE - Google LLC": "Google", "NETFLIX-ASN": "Netflix", "AMAZON-02": "Amazon",
		"CDN77 - Datacamp Limited": "Datacamp", "CLOUDFLARENET": "Cloudflarenet", "Apple Inc.": "Apple",
		"": "AS 64500", "FACEBOOK": "Facebook", "KPN KPN National": "KPN KPN National",
	} {
		if got := Short(Owner{ASN: 64500, Name: in}); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if Country("nl") != "the Netherlands" || Country("ZZ") != "ZZ" {
		t.Error("countries")
	}
}

func gz(t *testing.T, s string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(s))
	z.Close()
	return b.Bytes()
}

/* The keeper: fetched when due, read before it replaces the old, not
 * downloaded again when unchanged, kept on disk for the next start. */
func TestTheListIsFetchedKeptAndReplacedOnlyWhenItReads(t *testing.T) {
	var body atomic.Value
	body.Store(gz(t, sample))
	var asked, conditional atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write(body.Load().([]byte))
	}))
	defer srv.Close()
	dir := t.TempDir()
	k := &Keeper{Dir: dir, URL: srv.URL, Client: srv.Client()}
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1791480000, 0)
	if !k.Due(now) {
		t.Fatal("a list never fetched is not due")
	}
	if err := k.Fetch(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if o, ok := k.Lookup(netip.MustParseAddr("142.250.74.110")); !ok || o.ASN != 15169 {
		t.Errorf("after the fetch: %+v %v", o, ok)
	}
	if k.Due(now.Add(6*24*time.Hour)) || !k.Due(now.Add(Refresh)) {
		t.Error("due before a week, or not after it")
	}
	// Unchanged: asked conditionally, nothing replaced.
	if err := k.Fetch(context.Background(), now.Add(Refresh)); err != nil || conditional.Load() != 1 {
		t.Errorf("unchanged: %v, %d conditional", err, conditional.Load())
	}
	// A new start reads it from disk.
	k2 := &Keeper{Dir: dir}
	if err := k2.Open(); err != nil {
		t.Fatal(err)
	}
	if _, ok := k2.Lookup(netip.MustParseAddr("8.8.8.8")); !ok || k2.Now().Ranges != 5 || k2.Now().ETag != `"v1"` {
		t.Errorf("not kept: %+v", k2.Now())
	}
	// A download that does not read: the old list stays, the error is said, retried in a day.
	k2.URL, k2.Client = srv.URL, srv.Client()
	k2.state.ETag = ""
	body.Store([]byte("<html>not a list</html>"))
	if err := k2.Fetch(context.Background(), now.Add(8*24*time.Hour)); err == nil {
		t.Fatal("a page was taken for the list")
	}
	if _, ok := k2.Lookup(netip.MustParseAddr("8.8.8.8")); !ok {
		t.Error("the old list was lost")
	}
	if k2.Now().LastError == "" || k2.Due(now.Add(8*24*time.Hour+time.Hour)) || !k2.Due(now.Add(9*24*time.Hour)) {
		t.Errorf("a failure: %+v", k2.Now())
	}
	if _, err := os.Stat(filepath.Join(dir, listFile+".new")); !os.IsNotExist(err) {
		t.Error("the failed download was left behind")
	}
	if asked.Load() != 3 {
		t.Errorf("asked %d times", asked.Load())
	}
}

/* IPv6 bounds as two halves (1.189.0): the first and last address of a
 * range are in it, the ones either side are not -- across a carry from
 * the low half into the high one too. */
func TestIPv6RangesAreFoundToTheirEdges(t *testing.T) {
	tab, err := Parse(strings.NewReader(
		"2001:db8:0:0:ffff:ffff:ffff:fff0\t2001:db8:0:1::f\t64500\tNL\tEDGE-AS Edge B.V.\n" +
			"2001:db8:9::\t2001:db8:9::ff\t64501\tDE\tOTHER\n"))
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]int{
		"2001:db8:0:0:ffff:ffff:ffff:fff0": 64500, "2001:db8:0:0:ffff:ffff:ffff:ffff": 64500,
		"2001:db8:0:1::": 64500, "2001:db8:0:1::f": 64500,
		"2001:db8:0:0:ffff:ffff:ffff:ffef": 0, "2001:db8:0:1::10": 0,
		"2001:db8:9::": 64501, "2001:db8:9::ff": 64501, "2001:db8:9::100": 0, "2001:db8:8:ffff::": 0,
	} {
		o, ok := tab.Lookup(netip.MustParseAddr(addr))
		if (want == 0 && ok) || (want != 0 && (!ok || o.ASN != want)) {
			t.Errorf("%s: %+v %v, want AS %d", addr, o, ok, want)
		}
	}
}
