package conf

import (
	"os"
	"path/filepath"
	"testing"
)

// PANEL_CONF_TRACE (1.145.7): what smoke.sh reads to find paths outside its tree.
func TestTheKeysReadAreTraced(t *testing.T) {
	dir := t.TempDir()
	cf := filepath.Join(dir, "panel.conf")
	os.WriteFile(cf, []byte("fw_conf = /tmp/x/nft.conf\nempty =\n"), 0o644)
	c, err := Load(cf)
	if err != nil {
		t.Fatal(err)
	}
	// The trace file is opened once per process, at the first Load: set it by hand here.
	tf := filepath.Join(dir, "trace")
	f, _ := os.OpenFile(tf, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	traceFile = f
	defer func() { traceFile = nil; f.Close() }()
	c.Str("fw_conf", "/etc/nftables.conf")
	c.Str("empty", "/var/db/panel/x")
	c.Str("absent", "/var/db/panel/y")
	c.MustStr("fw_conf")
	c.MustStr("absent")
	b, _ := os.ReadFile(tf)
	want := "fw_conf\t/tmp/x/nft.conf\nempty\t/var/db/panel/x\nabsent\t/var/db/panel/y\nfw_conf\t/tmp/x/nft.conf\n"
	if string(b) != want {
		t.Errorf("traced:\n%q\nwant\n%q", b, want)
	}
}
