package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/backup"
	"panel/internal/broker/proto"
)

func backupReg(t *testing.T) (*Registry, BackupConfig) {
	t.Helper()
	d := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(d, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("fw/model.json", `{"rules":[{"id":"a"}]}`)
	write("wg/wg0.conf", "[Interface]\nPrivateKey = THEKEY\n")
	cfg := BackupConfig{
		Version:      "1.62.1",
		Host:         "panel-dev",
		PanelConf:    write("panel.conf", "lan_iface = eth1\n"),
		FirewallDir:  filepath.Join(d, "fw"),
		WireGuardDir: filepath.Join(d, "wg"),
		WGIface:      "wg0",
		Logger:       log.New(io.Discard, "", 0),
	}
	reg := NewRegistry()
	if err := RegisterBackupVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func backupVerb(t *testing.T, reg *Registry) *Verb {
	t.Helper()
	v, ok := reg.Lookup("core.backup.create")
	if !ok {
		t.Fatal("the verb was not registered")
	}
	return v
}

func runBackup(t *testing.T, reg *Registry, args string) map[string]any {
	t.Helper()
	v := backupVerb(t, reg)
	raw := json.RawMessage(args)
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			t.Fatalf("validate refused it: %v", err)
		}
	}
	got, err := v.Run(context.Background(), proto.Request{
		Args: raw, Actor: proto.Actor{User: "tester"}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func TestTheBackupVerbMakesAnArchiveThatOpens(t *testing.T) {
	reg, _ := backupReg(t)
	out := runBackup(t, reg,
		`{"passphrase":"a long enough passphrase",`+
			`"accounts":[{"username":"admin","totp_secret":"JBSWY3DPEHPK3PXP"}]}`)
	if out["ok"] != true {
		t.Fatalf("the verb refused: %v", out)
	}
	sealed, err := base64.StdEncoding.DecodeString(out["archive"].(string))
	if err != nil {
		t.Fatal(err)
	}
	_, payload, err := backup.Open(sealed, "a long enough passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c, err := backup.Parse(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.WireGuardConf, "THEKEY") {
		t.Error("the WireGuard key did not reach the archive")
	}
	if !strings.Contains(string(c.Accounts), "admin") {
		t.Error("the accounts sent in did not reach the archive")
	}
}

func TestOnlyCiphertextLeavesTheRootTier(t *testing.T) {
	/* The property the two-tier arrangement exists for.
	 *
	 * panel-api sends accounts DOWN and gets a sealed archive back, so the
	 * WireGuard private key and the TOTP seeds never cross upward in
	 * clear. Checked against the verb's ACTUAL RESPONSE, because that is
	 * the thing that crosses -- reasoning about the code would not catch a
	 * field added later that happened to carry the contents.
	 */
	reg, _ := backupReg(t)
	out := runBackup(t, reg,
		`{"passphrase":"a long enough passphrase",`+
			`"accounts":[{"username":"admin","totp_secret":"JBSWY3DPEHPK3PXP"}]}`)
	blob, _ := json.Marshal(out)
	for _, leak := range []string{"THEKEY", "JBSWY3DPEHPK3PXP", "lan_iface", "PrivateKey"} {
		if strings.Contains(string(blob), leak) {
			t.Errorf("the verb's response carries %q in clear", leak)
		}
	}
}

func TestAShortPassphraseIsRefused(t *testing.T) {
	reg, _ := backupReg(t)
	/* Below the floor. The floor is four (lowered from twelve at the
	 * operator's request) because the archive's exposure depends on where
	 * it goes, which the panel cannot know -- but one or two characters is
	 * indistinguishable from no encryption at all. */
	err := backupVerb(t, reg).Validate(json.RawMessage(`{"passphrase":"ab"}`))
	if err == nil {
		t.Fatal("a two-character passphrase was accepted")
	}
	/* The refusal says WHY the bar is where it is. "Too short" invites
	 * picking the shortest thing that passes; naming what is in the file
	 * is the argument for choosing something better. */
	if !strings.Contains(err.Error(), "VPN key") {
		t.Errorf("the refusal does not say what is at stake: %v", err)
	}
}

func TestThePassphraseIsNotInTheAuditDetail(t *testing.T) {
	// The trail records that a backup was made -- worth knowing, since it
	// is a copy of every secret here -- and never what sealed it.
	reg, _ := backupReg(t)
	d := backupVerb(t, reg).Detail(
		json.RawMessage(`{"passphrase":"hunter2 hunter2 hunter2"}`))
	if strings.Contains(d, "hunter2") {
		t.Fatalf("the audit detail carries the passphrase: %q", d)
	}
	if d == "" {
		t.Fatal("the audit detail says nothing at all")
	}
}

func TestWhatCouldNotBeReadIsReported(t *testing.T) {
	/* A backup missing the VPN configuration looks exactly like a backup
	 * of a machine with no VPN, and the archive cannot tell them apart
	 * later. So the response says so at the moment it is made. */
	reg, cfg := backupReg(t)
	os.Remove(filepath.Join(cfg.WireGuardDir, "wg0.conf"))
	out := runBackup(t, reg, `{"passphrase":"a long enough passphrase"}`)
	if out["ok"] != true {
		t.Fatalf("one missing file failed the whole backup: %v", out)
	}
	if len(out["missing"].(map[string]string)) == 0 {
		t.Fatalf("nothing was reported as missing: %v", out)
	}
}

func TestTheVerbReadsOnlyWhatConfigurationNames(t *testing.T) {
	/* The verb takes NO paths from its caller, and this is why: one that
	 * did would read any file on the appliance and hand it back encrypted
	 * to whoever asked -- an exfiltration primitive with a passphrase
	 * field. The unveil list is therefore exhaustive, and is built from
	 * the configured paths rather than from the request. */
	reg, cfg := backupReg(t)
	v := backupVerb(t, reg)
	if len(v.Needs) == 0 {
		t.Fatal("the verb declares no paths, so unveil would not narrow it")
	}
	allowed := map[string]bool{
		cfg.PanelConf: true, cfg.FirewallDir: true, cfg.DHCPDir: true,
		cfg.WireGuardDir: true, cfg.TLSCert: true, cfg.TLSKey: true,
		cfg.BlocklistDir: true,
	}
	for _, n := range v.Needs {
		if !allowed[n.Path] {
			t.Errorf("the verb may read %q, which configuration did not name", n.Path)
		}
		if strings.Contains(n.Perms, "w") || strings.Contains(n.Perms, "c") {
			t.Errorf("%q is writable to a verb that only reads", n.Path)
		}
	}
}

func TestAShortButAllowedPassphraseStillWorks(t *testing.T) {
	/* Four characters is weak and permitted, and the pair of tests is the
	 * point: the floor exists, and above it the choice is the operator's.
	 * The page warns and the broker logs; neither refuses. */
	reg, _ := backupReg(t)
	if err := backupVerb(t, reg).Validate(json.RawMessage(`{"passphrase":"abcd"}`)); err != nil {
		t.Fatalf("a four-character passphrase was refused: %v", err)
	}
	out := runBackup(t, reg, `{"passphrase":"abcd"}`)
	if out["ok"] != true {
		t.Fatalf("a backup with a short passphrase did not get made: %v", out)
	}
	/* And it is still a real archive -- a weak passphrase must not mean a
	 * weaker format. The stretching and the sealing are unchanged; only
	 * the guess space is smaller. */
	sealed, err := base64.StdEncoding.DecodeString(out["archive"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := backup.Open(sealed, "abcd"); err != nil {
		t.Fatalf("the archive would not open: %v", err)
	}
	if _, _, err := backup.Open(sealed, "abce"); err == nil {
		t.Fatal("a wrong passphrase opened a short-passphrase archive")
	}
}

func previewVerb(t *testing.T, reg *Registry) *Verb {
	t.Helper()
	v, ok := reg.Lookup("core.backup.preview")
	if !ok {
		t.Fatal("the preview verb was not registered")
	}
	return v
}

func runPreview(t *testing.T, reg *Registry, args string) map[string]any {
	t.Helper()
	v := previewVerb(t, reg)
	raw := json.RawMessage(args)
	if err := v.Validate(raw); err != nil {
		t.Fatalf("validate refused it: %v", err)
	}
	got, err := v.Run(context.Background(), proto.Request{
		Args: raw, Actor: proto.Actor{User: "tester"}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

// anArchive makes a real one through the create verb, so the preview is
// tested against what the panel actually produces rather than a fixture
// that could drift from it.
func anArchive(t *testing.T, reg *Registry, pass string) string {
	t.Helper()
	out := runBackup(t, reg, `{"passphrase":"`+pass+`",`+
		`"accounts":[{"username":"robin"},{"username":"bob"}]}`)
	if out["ok"] != true {
		t.Fatalf("could not make an archive: %v", out)
	}
	return out["archive"].(string)
}

func TestThePreviewSaysWhereAFileCameFromBeforeAskingForAnything(t *testing.T) {
	/* The header is readable without the passphrase, and reported without
	 * it: somebody needs to know they have the right file before going to
	 * find the passphrase for it. */
	reg, _ := backupReg(t)
	a := anArchive(t, reg, "a long enough passphrase")
	out := runPreview(t, reg, `{"archive":"`+a+`"}`)
	if out["ok"] != false || out["need_passphrase"] != true {
		t.Fatalf("expected a request for the passphrase: %v", out)
	}
	if out["from"] != "panel-dev" {
		t.Errorf("the origin was not reported: %v", out["from"])
	}
}

func TestThePreviewChangesNothing(t *testing.T) {
	/* The whole point of a preview. Asserted on the files rather than by
	 * reading the code, because "read-only" is a claim about behaviour. */
	reg, cfg := backupReg(t)
	a := anArchive(t, reg, "a long enough passphrase")
	before, err := os.ReadFile(cfg.PanelConf)
	if err != nil {
		t.Fatal(err)
	}
	runPreview(t, reg, `{"archive":"`+a+`","passphrase":"a long enough passphrase",`+
		`"accounts":["robin","alice"]}`)
	after, _ := os.ReadFile(cfg.PanelConf)
	if string(before) != string(after) {
		t.Fatal("previewing a restore changed panel.conf")
	}
}

func TestThePreviewNamesTheAccountsItWouldTouch(t *testing.T) {
	reg, _ := backupReg(t)
	a := anArchive(t, reg, "a long enough passphrase")
	out := runPreview(t, reg, `{"archive":"`+a+`","passphrase":"a long enough passphrase",`+
		`"accounts":["robin","alice"]}`)
	if out["ok"] != true {
		t.Fatalf("the preview failed: %v", out)
	}
	blob, _ := json.Marshal(out["differences"])
	if !strings.Contains(string(blob), "robin") {
		t.Error("the account that would be replaced was not named")
	}
	if !strings.Contains(string(blob), "alice") {
		t.Error("the account that would be removed was not named")
	}
}

func TestTheWrongPassphraseIsReportedWithTheOrigin(t *testing.T) {
	// So somebody who mistyped can still see they have the right file.
	reg, _ := backupReg(t)
	a := anArchive(t, reg, "a long enough passphrase")
	out := runPreview(t, reg, `{"archive":"`+a+`","passphrase":"wrong one entirely"}`)
	if out["ok"] != false {
		t.Fatal("a wrong passphrase previewed successfully")
	}
	if out["from"] != "panel-dev" {
		t.Errorf("the origin was dropped when the passphrase failed: %v", out)
	}
}

func TestSomethingThatIsNotABackupIsRejectedEarly(t *testing.T) {
	reg, _ := backupReg(t)
	junk := base64.StdEncoding.EncodeToString([]byte("this is a photograph"))
	out := runPreview(t, reg, `{"archive":"`+junk+`"}`)
	if out["ok"] != false {
		t.Fatal("a file that is not a backup was accepted")
	}
	if out["need_passphrase"] == true {
		t.Error("it asked for a passphrase for a file that is not a backup")
	}
}

func TestTheInterfacesOfferedExcludeLoopback(t *testing.T) {
	/* Nobody serves a LAN on lo, and offering it as an answer to "which
	 * interface is the LAN" is offering a wrong one. */
	for _, n := range interfaceNames() {
		if n == "lo" {
			t.Fatal("loopback was offered as a LAN interface")
		}
	}
}

func TestTheRestoreWritesOnlyWhatItRestores(t *testing.T) {
	/* The restore's unveil list mirrors what ApplyRestore writes, not
	 * everything a backup reads: it does not write the TLS key or the
	 * blocklist directory, so it must not be able to.
	 *
	 * And no `c` on a regular file. Landlock accepts create only on a
	 * directory, so `rwc` on panel.conf returns EINVAL and the BROKER
	 * REFUSES TO START -- the whole appliance, for a permission on one
	 * file. It failed closed, which is right, and the smoke test found it
	 * on the first run.
	 */
	reg, cfg := backupReg(t)
	v, ok := reg.Lookup("core.backup.restore")
	if !ok {
		t.Fatal("the restore verb was not registered")
	}
	byPath := map[string]string{}
	for _, n := range v.Needs {
		byPath[n.Path] = n.Perms
	}
	if p, ok := byPath[cfg.PanelConf]; !ok || strings.Contains(p, "c") {
		t.Errorf("panel.conf has perms %q; a file may not be creatable", p)
	}
	if p := byPath[cfg.FirewallDir]; !strings.Contains(p, "w") {
		t.Errorf("the firewall model directory is not writable: %q", p)
	}
	if _, ok := byPath[cfg.TLSKey]; ok && cfg.TLSKey != "" {
		t.Error("the restore may reach the TLS key, which it never writes")
	}
}

/* A backup carries which modules are on; the preview names what a restore
 * would switch; the restore keeps the plan; the state says where switching
 * is (1.146.0, decision 225). */
func TestABackupCarriesTheModulesAndARestoreSwitchesThem(t *testing.T) {
	g := fakeRouterGate(t)
	ctx := context.Background()
	actor := proto.Actor{User: "x"}
	g.set(ctx, actor, "b", false)
	d := t.TempDir()
	conf := filepath.Join(d, "panel.conf")
	os.WriteFile(conf, []byte("lan_iface = eth1\n"), 0o600)
	cfg := BackupConfig{Version: "1.146.0", Host: "panel-dev", PanelConf: conf,
		RestoreDir: filepath.Join(d, "restore"), Gate: g,
		Modules: NewRestoreModules(g, filepath.Join(d, "restore"), log.New(io.Discard, "", 0)),
		Logger:  log.New(io.Discard, "", 0)}
	reg := NewRegistry()
	if err := RegisterBackupVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	out := runBackup(t, reg, `{"passphrase":"abcd","accounts":[{"username":"robin"}]}`)
	sealed, _ := base64.StdEncoding.DecodeString(out["archive"].(string))
	_, payload, err := backup.Open(sealed, "abcd")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := backup.Parse(payload)
	want := map[string]bool{"router": true, "firewall": true, "a": true, "b": false}
	if len(c.Modules) != len(want) {
		t.Fatalf("the backup carries %v", c.Modules)
	}
	for id, on := range want {
		if c.Modules[id] != on {
			t.Errorf("%s: %v in the backup", id, c.Modules[id])
		}
	}

	// This machine since: A off, B on.
	g.set(ctx, actor, "a", false)
	g.set(ctx, actor, "b", true)
	arch := out["archive"].(string)
	pv := runPreview(t, reg, `{"archive":"`+arch+`","passphrase":"abcd","accounts":["robin"]}`)
	said := ""
	for _, d := range pv["differences"].([]backup.Difference) {
		if d.Kind == "modules" {
			said += d.What + ": " + d.Detail + "\n"
		}
	}
	if !strings.Contains(said, "modules would be switched on: A is on") ||
		!strings.Contains(said, "modules would be switched off: B is off") {
		t.Errorf("the preview said:\n%s", said)
	}

	v, _ := reg.Lookup("core.backup.restore")
	raw, _ := json.Marshal(map[string]any{"archive": arch, "passphrase": "abcd",
		"current_accounts": []map[string]string{{"username": "robin"}}})
	got, err := v.Run(ctx, proto.Request{Args: raw, Actor: actor})
	if err != nil || got.(map[string]any)["ok"] != true {
		t.Fatalf("restore: %v %v", got, err)
	}
	if wrote := got.(map[string]any)["wrote"].([]string); !strings.Contains(strings.Join(wrote, ","), "which modules are on") {
		t.Errorf("wrote %v", wrote)
	}
	sv, _ := reg.Lookup("core.backup.restore.state")
	st, _ := sv.Run(ctx, proto.Request{Actor: actor})
	mods, _ := st.(map[string]any)["modules"].(map[string]any)
	if mods["state"] != backup.PlanApply || strings.Join(mods["on"].([]string), ",") != "A" {
		t.Errorf("the state: %v", st)
	}
	// Nothing is switched until the broker starts again.
	if g.Enabled("a") || !g.Enabled("b") {
		t.Error("switched before the restart")
	}
	// An undo while the broker runs switches them back now, not at the next start.
	uv, _ := reg.Lookup("core.backup.restore.undo")
	if res, _ := uv.Run(ctx, proto.Request{Actor: actor}); res.(map[string]any)["ok"] != true {
		t.Fatalf("undo: %v", res)
	}
	select {
	case <-cfg.Modules.kick:
	default:
		t.Error("the undo did not ask for the modules to be switched back")
	}
}

/* For the NAS (1.183.0): the digest of what a backup holds; asked again
 * with it, and nothing has changed, nothing is sealed. */
func TestABackupWithNothingChangedIsNotMade(t *testing.T) {
	reg, cfg := backupReg(t)
	args := `{"passphrase":"a long enough passphrase","accounts":[{"username":"admin"}]`
	first := runBackup(t, reg, args+`}`)
	d, _ := first["digest"].(string)
	if first["ok"] != true || len(d) != 64 || first["archive"] == nil {
		t.Fatalf("%v", first)
	}
	same := runBackup(t, reg, args+`,"if_changed":"`+d+`"}`)
	if same["same"] != true || same["archive"] != nil || same["digest"] != d {
		t.Errorf("unchanged: %v", same)
	}
	other := runBackup(t, reg, args+`,"if_changed":"`+strings.Repeat("0", 64)+`"}`)
	if other["archive"] == nil || other["same"] != nil {
		t.Errorf("another digest: %v", other)
	}
	os.WriteFile(cfg.PanelConf, []byte("lan_iface = eth2\n"), 0o600)
	changed := runBackup(t, reg, args+`,"if_changed":"`+d+`"}`)
	if changed["archive"] == nil || changed["digest"] == d {
		t.Errorf("changed: %v", changed)
	}
}
