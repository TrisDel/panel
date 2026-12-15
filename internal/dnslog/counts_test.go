package dnslog

import (
	"os"
	"path/filepath"
	"testing"
)

/* Counts, for the DNS page's overview (1.188.0): the day's questions and
 * blocked answers, read only as the log grows -- the overview used to read
 * the whole log and copy it on every request. An upstream NXDOMAIN is not a
 * block; a log with no questions in it says so with none. */
func TestCountsReadOnlyWhatWasAdded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dnsmasq.log")
	write := func(s string) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	r := &Reader{Path: path}
	if _, _, err := r.Counts(); err == nil {
		t.Error("no log: no error")
	}
	write("Oct  9 06:12:00 dnsmasq[9]: started, version 2.90\n")
	if q, b, err := r.Counts(); err != nil || q != 0 || b != 0 {
		t.Errorf("no questions: %d %d %v", q, b, err)
	}
	write("Oct  9 06:12:03 dnsmasq[9]: query[A] doubleclick.net from 192.168.50.72\n" +
		"Oct  9 06:12:03 dnsmasq[9]: config doubleclick.net is NXDOMAIN\n" +
		"Oct  9 06:12:04 dnsmasq[9]: query[A] nosuch.example from 192.168.50.9\n" +
		"Oct  9 06:12:04 dnsmasq[9]: reply nosuch.example is NXDOMAIN\n")
	if q, b, _ := r.Counts(); q != 2 || b != 1 {
		t.Errorf("first look: %d questions, %d blocked; want 2, 1", q, b)
	}
	before := r.off
	write("Oct  9 06:12:05 dnsmasq[9]: query[AAAA] ads.example from 192.168.50.72\n" +
		"Oct  9 06:12:05 dnsmasq[9]: config ads.example is NXDOMAIN\n")
	if q, b, _ := r.Counts(); q != 3 || b != 2 {
		t.Errorf("after more: %d questions, %d blocked; want 3, 2", q, b)
	}
	if r.off <= before {
		t.Errorf("the second look did not read on from where the first stopped: %d then %d", before, r.off)
	}
	// Nothing new: the same figures, nothing read.
	at := r.off
	if q, b, _ := r.Counts(); q != 3 || b != 2 || r.off != at {
		t.Errorf("nothing new: %d %d, read to %d from %d", q, b, r.off, at)
	}
}

// Unbound's lines (1.201.0): a question, and a blocked answer naming who asked.
func TestUnboundsLinesAreCounted(t *testing.T) {
	var d Day
	d.Feed("Oct 29 06:12:01 unbound[812:0] info: start of service (unbound 1.22.0).\n" +
		"Oct 29 06:12:01 unbound[812:0] info: 192.168.50.72 doubleclick.net. A IN\n" +
		"Oct 29 06:12:01 unbound[812:1] info: rpz: applied [blocklist] doubleclick.net. rpz-nxdomain 192.168.50.72@41234 doubleclick.net. A IN\n" +
		"Oct 29 06:12:02 unbound[812:1] info: 192.168.50.9 example.com. AAAA IN\n" +
		"Oct 29 06:12:02 unbound[812:1] info: fe80::1 example.com. A IN\n")
	if d.Questions != 3 || d.Blocked != 1 || d.First != "06:12" {
		t.Fatalf("%d asked, %d blocked, first %q", d.Questions, d.Blocked, d.First)
	}
	top := d.TopBlocked(5)
	if len(top) != 1 || top[0].Name != "doubleclick.net" || len(top[0].By) != 1 || top[0].By[0].Client != "192.168.50.72" {
		t.Errorf("%+v", top)
	}
	if a := d.Asking(5); len(a) != 3 {
		t.Errorf("asking: %+v", a)
	}
}
