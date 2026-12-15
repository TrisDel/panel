package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sources(t *testing.T) Sources {
	t.Helper()
	d := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bl := filepath.Join(d, "blocklists")
	os.MkdirAll(bl, 0o700)
	os.WriteFile(filepath.Join(bl, "ads.conf"), []byte("x"), 0o600)
	return Sources{
		PanelConf:     write("panel.conf", "lan_iface = eth1\n"),
		FirewallModel: write("fw.json", `{"rules":[{"id":"a"}]}`),
		DHCPModel:     write("dhcp.json", `{"interface":"eth1"}`),
		WireGuardConf: write("wg0.conf", "[Interface]\nPrivateKey = SECRET\n"),
		TLSCert:       write("panel.crt", "CERT"),
		TLSKey:        write("panel.key", "KEY"),
		BlocklistDir:  bl,
	}
}

func TestCollectGathersEveryPart(t *testing.T) {
	c, err := Collect(sources(t), "1.62.0", "panel-dev",
		json.RawMessage(`[{"username":"admin"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.PanelConf, "lan_iface") {
		t.Error("panel.conf was not collected")
	}
	if c.FirewallModel == nil || c.DHCPModel == nil {
		t.Error("a model was not collected")
	}
	if !strings.Contains(c.WireGuardConf, "PrivateKey") {
		t.Error("the WireGuard configuration was not collected")
	}
	if len(c.Blocklists) != 1 || c.Blocklists[0] != "ads.conf" {
		t.Errorf("blocklists: %v", c.Blocklists)
	}
	if len(c.Accounts) == 0 {
		t.Error("accounts were not carried")
	}
	if c.Missing != nil {
		t.Errorf("nothing should be missing: %v", c.Missing)
	}
}

func TestAMissingOptionalPartIsRecordedNotFatal(t *testing.T) {
	/* A machine with no VPN still gets a backup of everything else. And
	 * "this backup has no VPN" is recorded rather than left to be inferred
	 * from an absence -- at restore those want different answers from
	 * "this backup could not read your VPN". */
	src := sources(t)
	src.WireGuardConf = filepath.Join(t.TempDir(), "nope.conf")
	c, err := Collect(src, "1.62.0", "panel-dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.PanelConf == "" {
		t.Error("one missing file lost the rest of the backup")
	}
	if c.Missing["WireGuard configuration"] == "" {
		t.Errorf("the absence was not recorded: %v", c.Missing)
	}
}

func TestAnUnparseableModelIsRecordedNotCarried(t *testing.T) {
	/* Putting it in the archive anyway moves the failure to the restore --
	 * onto a machine that is probably already in trouble. */
	src := sources(t)
	os.WriteFile(src.FirewallModel, []byte("{not json"), 0o600)
	c, err := Collect(src, "1.62.0", "panel-dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.FirewallModel != nil {
		t.Error("an unparseable model was carried into the archive")
	}
	if !strings.Contains(c.Missing["firewall model"], "valid JSON") {
		t.Errorf("missing: %v", c.Missing)
	}
}

func TestABackupOfNothingIsAFailure(t *testing.T) {
	/* Handing somebody an archive of nothing, which restores nothing, is
	 * the worst outcome available: it looks like a backup. */
	if _, err := Collect(Sources{}, "1.62.0", "panel-dev", nil); err == nil {
		t.Fatal("a backup with no sources at all reported success")
	}
}

func TestContentsSurviveTheArchive(t *testing.T) {
	// Collect, seal, open, parse -- the whole path, because each half
	// passing says nothing about the join.
	c, err := Collect(sources(t), "1.62.0", "panel-dev",
		json.RawMessage(`[{"username":"admin","totp_secret":"JBSWY3DPEHPK3PXP"}]`))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := c.Payload()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(Header{Panel: "1.62.0", Host: "panel-dev",
		CreatedAt: time.Now()}, payload, "a passphrase")
	if err != nil {
		t.Fatal(err)
	}
	// The secrets that went in must not be readable in what comes out.
	for _, leak := range []string{"SECRET", "JBSWY3DPEHPK3PXP", "lan_iface"} {
		if strings.Contains(string(sealed), leak) {
			t.Errorf("the sealed archive contains %q in clear", leak)
		}
	}
	_, payload2, err := Open(sealed, "a passphrase")
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(payload2)
	if err != nil {
		t.Fatal(err)
	}
	if back.WireGuardConf != c.WireGuardConf || back.Host != "panel-dev" {
		t.Fatal("the contents did not survive the round trip")
	}
}

func TestTheFilenameIsSafeAndTellsThemApart(t *testing.T) {
	at := time.Date(2026, 9, 16, 20, 5, 0, 0, time.UTC)
	got := Filename("panel-dev", at)
	if got != "panel-dev-2026-09-16-2005.panelbackup" {
		t.Fatalf("filename: %q", got)
	}
	// The hostname comes from the machine and becomes a filename on
	// somebody else's computer.
	if bad := Filename("../../etc/passwd", at); strings.Contains(bad, "/") ||
		strings.Contains(bad, "..") {
		t.Fatalf("a hostname escaped into the filename: %q", bad)
	}
	if Filename("", at) == "" {
		t.Fatal("an empty hostname produced an empty filename")
	}
}

/* The digest (1.183.0): the same contents taken at another time are the
 * same; anything else in them is not. */
func TestTheDigestLeavesOutWhenItWasTaken(t *testing.T) {
	a := &Contents{TakenAt: time.Now(), PanelConf: "x = 1\n", Accounts: []byte(`[{"username":"anna"}]`)}
	b := *a
	b.TakenAt = a.TakenAt.Add(time.Hour)
	if a.Digest() != b.Digest() || len(a.Digest()) != 64 {
		t.Errorf("taken later: %s %s", a.Digest(), b.Digest())
	}
	c := *a
	c.PanelConf = "x = 2\n"
	d := *a
	d.Accounts = []byte(`[{"username":"ben"}]`)
	if c.Digest() == a.Digest() || d.Digest() == a.Digest() {
		t.Error("changed, the same")
	}
	if a.TakenAt.IsZero() {
		t.Error("the digest changed the contents")
	}
}
