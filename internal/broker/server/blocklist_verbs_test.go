package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* Only the reload verb is here now.
 *
 * 1.15.2 added write and remove as well, on the reasoning that the
 * blocklist files live somewhere only root can write. They do not --
 * /var/db/panel belongs to `_panel` and panel-api writes them directly --
 * so those verbs were called by nothing and were removed at 1.15.3, along
 * with the tests that covered them. The path-escape test went with them
 * because there is no longer a path here to escape from.
 *
 * What remains needs privilege and cannot be tested without a running
 * dnsmasq: signalling a process this tier does not own. The scheduler
 * tests in internal/api cover the part that decides when it happens.
 */
func TestTheReloadVerbIsRegistered(t *testing.T) {
	reg := NewRegistry()
	if err := RegisterBlocklistVerbs(reg, BlocklistConfig{}); err != nil {
		t.Fatal(err)
	}
	v, ok := reg.Lookup("dns.blocklist.reload")
	if !ok {
		t.Fatal("dns.blocklist.reload is not registered")
	}
	if !v.Mutates {
		t.Error("reloading changes what the resolver answers, so it mutates")
	}
	// The verbs that were removed must stay removed: re-adding one would
	// be a second way to write files panel-api already writes.
	for _, gone := range []string{"dns.blocklist.write", "dns.blocklist.remove"} {
		if _, ok := reg.Lookup(gone); ok {
			t.Errorf("%s is back; panel-api writes these files itself", gone)
		}
	}
}

/* Both resolvers are told (1.200.1): the home's dnsmasq and the Isolated
 * and Guest networks', each a parent with its own child; one picked at
 * random left the other with the old names, or without encrypted DNS's
 * fallback. */
func TestEveryDnsmasqIsFound(t *testing.T) {
	proc := t.TempDir()
	mk := func(pid, ppid int, comm string) {
		d := filepath.Join(proc, fmt.Sprint(pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "comm"), []byte(comm+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(fmt.Sprintf("%d (%s) S %d 0 0", pid, comm, ppid)), 0o644)
	}
	mk(1, 0, "systemd")
	mk(500, 1, "dnsmasq")   // the home's
	mk(501, 500, "dnsmasq") // its helper
	mk(900, 1, "dnsmasq")   // the networks'
	mk(901, 900, "dnsmasq")
	mk(77, 1, "panel-brokerd")
	got, err := findDnsmasqParents(proc)
	if err != nil || len(got) != 2 || got[0] != 500 || got[1] != 900 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := findDnsmasqParents(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("none: %v", err)
	}
}
