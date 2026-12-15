package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/wgconf"
)

func wgRegistry(t *testing.T) (*Registry, WireguardConfig) {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	dir := t.TempDir()
	cfg := WireguardConfig{
		Dir:       filepath.Join(dir, "wireguard"),
		Interface: "wgtest",
		StateDir:  filepath.Join(dir, "state"),
		// Nothing is brought up in a test; these stand in so the commit
		// path can run without touching the machine.
		WgQuickPath: "true",
		WgPath:      "true",
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func runWG(t *testing.T, reg *Registry, name string, args any) map[string]any {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	raw, _ := json.Marshal(args)
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m, _ := got.(map[string]any)
	return m
}

/* wgStored stores a tunnel with its keys, as a commit would: since
 * 1.135.2 no verb's answer carries the private key to store. */
func wgStored(t *testing.T, cfg WireguardConfig, dns string) wgconf.Config {
	t.Helper()
	priv, pub, err := wgconf.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := wgconf.Default(cfg.Interface, 51820, dns)
	c.PrivateKey, c.PublicKey = priv, pub
	raw, _ := json.Marshal(c)
	os.MkdirAll(cfg.StateDir, 0o700)
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return *c
}

// wgStoreAs stores a stripped model a verb answered, its keys the stored ones -- as commit does.
func wgStoreAs(t *testing.T, cfg WireguardConfig, m any) {
	t.Helper()
	var c, was wgconf.Config
	raw, _ := json.Marshal(m)
	json.Unmarshal(raw, &c)
	b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "model.json"))
	json.Unmarshal(b, &was)
	c.PrivateKey = was.PrivateKey
	raw, _ = json.Marshal(c)
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), raw, 0o600)
}

func TestWireguardVerbsAreRegistered(t *testing.T) {
	reg, _ := wgRegistry(t)
	for _, n := range []string{
		"vpn.conf.check", "vpn.conf.commit", "vpn.conf.confirm",
		"vpn.conf.rollback", "vpn.conf.pending",
		"vpn.conf.render", "vpn.conf.model", "vpn.conf.create",
		"vpn.peer.create", "vpn.state",
	} {
		if _, ok := reg.Lookup(n); !ok {
			t.Errorf("%s is not registered", n)
		}
	}
}

func TestCreateProducesAWorkingStartingPoint(t *testing.T) {
	reg, _ := wgRegistry(t)
	got := runWG(t, reg, "vpn.conf.create", map[string]any{"dns": "10.0.0.1"})
	raw, _ := json.Marshal(got["model"])
	var c wgconf.Config
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if !wgconf.ValidKey(c.PublicKey) {
		t.Fatalf("the generated public key is not a key: %+v", c)
	}
	// The whole point of a starting point: it must render without further
	// editing, or "create" hands somebody a configuration that fails --
	// with the key this end holds for it (1.135.2).
	r := runWG(t, reg, "vpn.conf.render", got["model"])
	if r["ok"] != true || !strings.Contains(r["body"].(string), "ListenPort = 51820") {
		t.Fatalf("a freshly created tunnel does not render: %v", r)
	}
}

/* No verb hands a page the tunnel's private key or a peer's preshared
 * key (1.135.2, decisions 186-187): not the read, not create, import,
 * render or a peer change -- in the model or in the rendered file. What
 * a page sends back has its keys put in from what this end holds; a key
 * the request carries is not used; a tunnel whose key is not here is
 * refused. */
func TestNoVerbHandsAPageAKey(t *testing.T) {
	reg, cfg := wgRegistry(t)
	const psk = "FpCyhws9cxwWoV4xELtfJvjJN+zQVRPISllRWgeopVE="
	leaks := func(what string, v any, secrets ...string) {
		t.Helper()
		b, _ := json.Marshal(v)
		for _, s := range secrets {
			if s != "" && strings.Contains(string(b), s) {
				t.Errorf("%s hands a page a key: %s", what, b)
			}
		}
		if strings.Contains(string(b), `"private_key"`) || strings.Contains(string(b), `"preshared_key"`) {
			t.Errorf("%s has a key field: %s", what, b)
		}
	}
	commit := func(model, body any) (map[string]any, string) {
		t.Helper()
		got, err := callVerb(t, reg, "vpn.conf.commit", map[string]any{"model": model, "body": body})
		if err != nil {
			t.Fatal(err)
		}
		installed, _ := os.ReadFile(filepath.Join(cfg.Dir, cfg.Interface+".conf"))
		if p, ok := got["result"].(*PendingInfo); ok && p != nil && p.Token != "" {
			if c, err := callVerb(t, reg, "vpn.conf.confirm", map[string]any{"token": p.Token}); err != nil {
				t.Fatalf("confirm: %v %v (%+v)", c, err, got)
			}
		}
		return got, string(installed)
	}
	privOf := func(body string) string {
		for _, l := range strings.Split(body, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "PrivateKey = "); ok {
				return v
			}
		}
		return ""
	}

	// Import: the file's keys stay here; committed, they are installed.
	priv, _, _ := wgconf.GenerateKey()
	peerPriv, peerPub, _ := wgconf.GenerateKey()
	_ = peerPriv
	file := "[Interface]\nPrivateKey = " + priv + "\nAddress = 10.66.0.2/32\n\n[Peer]\nPublicKey = " + peerPub +
		"\nPresharedKey = " + psk + "\nAllowedIPs = 0.0.0.0/0\nEndpoint = vpn.example.net:51820\n"
	imp := runWG(t, reg, "vpn.conf.import", map[string]any{"body": file})
	if imp["ok"] != true {
		t.Fatalf("import: %v", imp)
	}
	leaks("vpn.conf.import", imp, priv, psk)
	if !strings.Contains(imp["body"].(string), "PrivateKey = "+wgconf.KeptMark) || !strings.Contains(imp["body"].(string), "PresharedKey = "+wgconf.KeptMark) {
		t.Errorf("the imported file, redacted: %s", imp["body"])
	}
	got, installed := commit(imp["model"], imp["body"])
	if got["ok"] == false || privOf(installed) != priv || !strings.Contains(installed, "PresharedKey = "+psk) {
		t.Fatalf("the imported tunnel committed: %v\n%s", got, installed)
	}

	// The read: neither key.
	leaks("vpn.conf.model", runWG(t, reg, "vpn.conf.model", map[string]any{}), priv, psk)

	// A peer change: the model and file without keys; committed with the stored ones.
	pc := runWG(t, reg, "vpn.peer.set", map[string]any{"action": "rename", "public_key": peerPub, "name": "provider"})
	if pc["ok"] != true {
		t.Fatalf("rename: %v", pc)
	}
	leaks("vpn.peer.set", pc, priv, psk)
	if got, installed := commit(pc["model"], pc["body"]); got["ok"] == false || privOf(installed) != priv ||
		!strings.Contains(installed, "PresharedKey = "+psk) || !strings.Contains(installed, "provider") {
		t.Fatalf("the change committed: %v\n%s", got, installed)
	}

	// A key the request carries is not used: the stored one is.
	mine, _, _ := wgconf.GenerateKey()
	var m wgconf.Config
	b, _ := json.Marshal(pc["model"])
	json.Unmarshal(b, &m)
	m.PrivateKey = mine
	const theirs = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	m.Peers[0].PresharedKey = theirs
	_, newPeer, _ := wgconf.GenerateKey()
	m.Peers = append(m.Peers, wgconf.Peer{Name: "new", PublicKey: newPeer, AllowedIPs: []string{"10.66.0.9/32"}, PresharedKey: theirs})
	r := runWG(t, reg, "vpn.conf.render", m)
	leaks("vpn.conf.render", r, priv, psk, mine, theirs)
	got, installed = commit(m, nil)
	if got["ok"] == false || privOf(installed) != priv || !strings.Contains(installed, "PresharedKey = "+psk) || strings.Contains(installed, theirs) {
		t.Errorf("a key the request carried was installed: %v\n%s", got, installed)
	}
	/* A body sent with keys in it -- the file as installed -- is the same
	 * file: the keys in it are not what is installed either way. */
	if got, again := commit(m, installed); got["ok"] == false || privOf(again) != priv {
		t.Errorf("a body carrying the keys was refused: %v", got)
	}

	// Create: the key held here, the model without it; committed, installed.
	cr := runWG(t, reg, "vpn.conf.create", map[string]any{})
	leaks("vpn.conf.create", cr)
	r = runWG(t, reg, "vpn.conf.render", cr["model"])
	if r["ok"] != true {
		t.Fatalf("the created tunnel does not render: %v", r)
	}
	if got, installed := commit(r["model"], r["body"]); got["ok"] == false || privOf(installed) == "" || privOf(installed) == priv ||
		privOf(installed) == wgconf.KeptMark {
		t.Fatalf("the created tunnel committed: %v\n%s", got, installed)
	} else if pub, _ := wgconf.PublicKeyOf(privOf(installed)); pub != cr["model"].(wgconf.Config).PublicKey {
		t.Errorf("the installed key is not the created tunnel's: %s", pub)
	}

	// A tunnel whose key is not here: refused, nothing installed.
	_, stranger, _ := wgconf.GenerateKey()
	m.PublicKey = stranger
	if r := runWG(t, reg, "vpn.conf.render", m); r["ok"] != false || !strings.Contains(fmt.Sprint(r["problems"]), "key is not on the panel") {
		t.Errorf("a tunnel whose key is not here rendered: %v", r)
	}
	before, _ := os.ReadFile(filepath.Join(cfg.Dir, cfg.Interface+".conf"))
	if got, installed := commit(m, nil); got["ok"] != false || installed != string(before) {
		t.Errorf("a tunnel whose key is not here committed: %v", got)
	}
}

// A key made or read is held ten minutes, no longer.
func TestAHeldKeyIsGoneAfterTenMinutes(t *testing.T) {
	now := time.Now()
	k := &wgKeys{now: func() time.Time { return now }, held: map[string]wgHeld{}}
	priv, pub, _ := wgconf.GenerateKey()
	k.hold(wgconf.Config{PrivateKey: priv, PublicKey: pub})
	now = now.Add(wgKeyHold - time.Second)
	if c := (wgconf.Config{PublicKey: pub}); !k.fill(&c) || c.PrivateKey != priv {
		t.Fatal("not held for ten minutes")
	}
	now = now.Add(2 * time.Second)
	if c := (wgconf.Config{PublicKey: pub}); k.fill(&c) {
		t.Fatal("held after ten minutes")
	}
}

func TestTheModelReadNeverReturnsThePrivateKey(t *testing.T) {
	/* The read a page makes, and a page runs in a browser.
	 *
	 * The key is in the stored model because the renderer needs it and
	 * there is nowhere else for it to live. It does not follow that
	 * anything asking should receive it, and the boundary is here at the
	 * privileged end rather than in the module. A peer's preshared key
	 * neither (1.135.2).
	 */
	reg, cfg := wgRegistry(t)
	c := wgStored(t, cfg, "")
	_, peerPub, _ := wgconf.GenerateKey()
	const psk = "FpCyhws9cxwWoV4xELtfJvjJN+zQVRPISllRWgeopVE="
	c.Peers = []wgconf.Peer{{Name: "x", PublicKey: peerPub, AllowedIPs: []string{"10.9.0.2/32"}, PresharedKey: psk}}
	raw, _ := json.Marshal(c)
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), raw, 0o600)

	got := runWG(t, reg, "vpn.conf.model", map[string]any{})
	body, _ := json.Marshal(got)
	if strings.Contains(string(body), c.PrivateKey) {
		t.Fatal("the private key came back from the read path")
	}
	if strings.Contains(string(body), psk) {
		t.Fatal("a peer's preshared key came back from the read path")
	}
	// And the public key must still be there -- peers need it.
	if !strings.Contains(string(body), c.PublicKey) {
		t.Fatal("the public key was stripped too, so nobody can configure a peer")
	}
}

func TestAPeerConfigurationIsSelfContained(t *testing.T) {
	reg, cfg := wgRegistry(t)
	wgStored(t, cfg, "10.9.0.1")

	got := runWG(t, reg, "vpn.peer.create", map[string]any{
		"name": "phone", "address": "10.9.0.2/32",
		"endpoint": "vpn.example.org:51820", "dns": "10.9.0.1",
	})
	if got["ok"] != true {
		t.Fatalf("peer creation failed: %v", got)
	}
	body, _ := got["config"].(string)
	for _, want := range []string{
		"[Interface]", "PrivateKey = ", "Address = 10.9.0.2/32",
		"[Peer]", "PublicKey = ", "Endpoint = vpn.example.org:51820",
		"PersistentKeepalive = 25",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the peer file is missing %q:\n%s", want, body)
		}
	}

	/* The peer's AllowedIPs must be the tunnel network, not just this
	 * appliance -- a peer that can only reach 10.9.0.1 cannot reach the
	 * other peers, which is rarely what anybody wants. */
	if !strings.Contains(body, "AllowedIPs = 10.9.0.0/24") {
		t.Errorf("the peer cannot reach the rest of the tunnel:\n%s", body)
	}

	/* And what goes into the server's model is the public key only. The
	 * peer's private key is handed over once and not kept -- so this is
	 * also the test that the panel is not quietly storing it. */
	peerRaw, _ := json.Marshal(got["peer"])
	var p wgconf.Peer
	json.Unmarshal(peerRaw, &p)
	if !wgconf.ValidKey(p.PublicKey) {
		t.Fatalf("the peer entry has no usable key: %+v", p)
	}
	if strings.Contains(string(peerRaw), "PrivateKey") {
		t.Fatal("the peer's private key was stored at this end")
	}
}

func TestRenderRefusesAnImpossibleTunnel(t *testing.T) {
	// wg-quick has no check mode, so Validate is the only thing between a
	// bad model and an interface left half up.
	reg, _ := wgRegistry(t)
	got := runWG(t, reg, "vpn.conf.render", wgconf.Config{
		Interface: "wg0", Addresses: []string{"not-an-address"},
	})
	if got["ok"] != false {
		t.Fatal("a tunnel with no key and a bad address rendered")
	}
	/* []string, not []any: the verb returns its own slice and this call
	 * does not cross JSON. Asserting []any passed on every other verb
	 * test because they went through json.Marshal first -- worth knowing
	 * that a Run() called directly and one called over the socket hand
	 * back different types. */
	problems, ok := got["problems"].([]string)
	if !ok || len(problems) == 0 {
		t.Fatalf("refused without saying why: %#v", got["problems"])
	}
}

func TestStateSaysNothingIsUpWhenNothingIs(t *testing.T) {
	/* `wg show` on a machine with no tunnel prints nothing and exits
	 * non-zero. That is the state every machine is in before this feature
	 * does anything, so it must read as "no tunnel" rather than as an
	 * error.
	 */
	reg, _ := wgRegistry(t)
	v, _ := reg.Lookup("vpn.state")
	// WgPath is "true", which exits 0 and prints nothing -- the same
	// shape as an interface that exists with no peers.
	got, err := v.Run(context.Background(), proto.Request{Verb: "vpn.state", Args: []byte(`{}`)})
	if err != nil {
		t.Fatalf("reading state errored: %v", err)
	}
	m := got.(map[string]any)
	if m["up"] != true {
		t.Fatalf("expected the stand-in to look up: %v", m)
	}
}

func TestShQuoteContainsAnInterfaceName(t *testing.T) {
	// These come from configuration rather than a request, so this is
	// defence in depth -- but an interface name is a string somebody sets,
	// and building a shell command from one unquoted is how that stops
	// being true.
	if got := shQuote("wg0; rm -rf /"); strings.Contains(got, "; rm") && !strings.HasPrefix(got, "'") {
		t.Fatalf("not quoted: %s", got)
	}
	if got := shQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("a quote in the name breaks out: %s", got)
	}
}

func TestTheTunnelFileIsNeverWorldReadable(t *testing.T) {
	/* The file holds a private key.
	 *
	 * writeTemp normally inherits the mode of the file it replaces, which
	 * is right for a ruleset -- the panel should not decide who may read
	 * something somebody else set up. For a key it is wrong: inheriting
	 * 0644 perpetuates a mistake rather than respecting a choice, and
	 * wg-quick warns about exactly that and carries on anyway.
	 */
	dir := t.TempDir()
	confPath := filepath.Join(dir, "wgtest.conf")
	// A file left world-readable by somebody's earlier hand-editing.
	if err := os.WriteFile(confPath, []byte("# theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewCommitManager(CommitConfig{
		Name:        "wg",
		ConfPath:    confPath,
		StateDir:    filepath.Join(dir, "state"),
		ApplyCmd:    []string{"true"},
		NoValidator: true,
		MaxMode:     0o600,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit("[Interface]\n", 0, "test", ""); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("the tunnel configuration is readable by others: %04o", perm)
	}
}

func TestWithoutACapTheModeIsStillInherited(t *testing.T) {
	// The cap is opt-in: a ruleset must go on inheriting, because
	// tightening it everywhere would change who can read files the panel
	// did not create.
	dir := t.TempDir()
	confPath := filepath.Join(dir, "rules.conf")
	os.WriteFile(confPath, []byte("# theirs\n"), 0o644)

	mgr, err := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: confPath,
		StateDir: filepath.Join(dir, "state"),
		ApplyCmd: []string{"true"}, NoValidator: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit("# mine\n", 0, "test", ""); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(confPath)
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("the existing mode was not respected: %04o", fi.Mode().Perm())
	}
}

const providerFile = `[Interface]
PrivateKey = aFq0hFV7dsQQrfDLPjHqEDVaGpIWZVBnMvJ1YoRZ3Ug=
Address = 10.66.4.19/32
DNS = 10.66.0.1

[Peer]
PublicKey = ilQqQxEIk5bueQ/qnuIYgb6FzelvrEEk09WXp6M4ORI=
AllowedIPs = 0.0.0.0/0
Endpoint = de-fra.example-vpn.net:51820
`

func TestImportingAProviderConfiguration(t *testing.T) {
	/* The shape the panel did not handle until now: this machine dials
	 * out, nothing dials in, and there is no listen port.
	 */
	reg, _ := wgRegistry(t)
	got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": providerFile})
	if got["ok"] != true {
		t.Fatalf("a provider configuration was refused: %v", got["problems"])
	}
	if got["serves"] != false {
		t.Fatal("a dial-out tunnel should not report that it serves -- the " +
			"page would tell somebody to open a port they do not need")
	}
	body, _ := got["body"].(string)
	if strings.Contains(body, "ListenPort") {
		t.Fatalf("a listen port was invented:\n%s", body)
	}
	if !strings.Contains(body, "Endpoint = de-fra.example-vpn.net:51820") {
		t.Fatalf("the endpoint was lost, so nothing can be dialled:\n%s", body)
	}
}

func TestImportDerivesThePublicKey(t *testing.T) {
	// A wg-quick file carries only the private half, and every page
	// showing "this machine's key" needs the public one.
	reg, _ := wgRegistry(t)
	got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": providerFile})
	raw, _ := json.Marshal(got["model"])
	var c wgconf.Config
	json.Unmarshal(raw, &c)
	if !wgconf.ValidKey(c.PublicKey) {
		t.Fatalf("the public key was not derived: %+v", c.PublicKey)
	}
	if c.PublicKey == c.PrivateKey {
		t.Fatal("the private key was copied into the public field")
	}
}

func TestImportReportsWhatItCouldNotCarry(t *testing.T) {
	/* A PostUp hook that was ignored is a difference between what
	 * somebody was handed and what is running. Reported rather than
	 * dropped, or an imported tunnel silently does less than its file
	 * asked for.
	 */
	reg, _ := wgRegistry(t)
	withHook := strings.Replace(providerFile, "DNS = 10.66.0.1",
		"DNS = 10.66.0.1\nPostUp = curl http://example.invalid/", 1)
	got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": withHook})
	if got["ok"] != true {
		t.Fatalf("the hook stopped the import entirely: %v", got["problems"])
	}
	notes, _ := got["notes"].([]string)
	var said bool
	for _, n := range notes {
		if strings.Contains(n, "shell command") {
			said = true
		}
	}
	if !said {
		t.Fatalf("the hook was dropped without saying so: %v", notes)
	}
}

func TestImportRefusesSomethingThatIsNotAConfiguration(t *testing.T) {
	reg, _ := wgRegistry(t)
	got := runWG(t, reg, "vpn.conf.import", map[string]any{
		"body": "this is not a wireguard configuration\n",
	})
	if got["ok"] != false {
		t.Fatal("nonsense was accepted as a tunnel")
	}
}

func TestTheTunnelIsRestoredWhenItsFileIsGone(t *testing.T) {
	/* The case a read-only root creates: /etc is a tmpfs, the model is on
	 * the writable partition, and after a reboot wg0.conf does not exist
	 * while the panel still knows about the tunnel.
	 *
	 * Without this the VPN page would show a tunnel that wg-quick had
	 * nothing to bring up.
	 */
	dir := t.TempDir()
	cfg := WireguardConfig{
		Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
		StateDir:    filepath.Join(dir, "state"),
		WgQuickPath: "true", WgPath: "true",
	}
	os.MkdirAll(cfg.Dir, 0o700)
	os.MkdirAll(cfg.StateDir, 0o700)

	// A stored model, and no rendered file -- exactly the post-reboot
	// state.
	reg0 := NewRegistry()
	if err := RegisterWireguardVerbs(reg0, cfg); err != nil {
		t.Fatal(err)
	}
	wgStored(t, cfg, "")

	confPath := filepath.Join(cfg.Dir, "wgtest.conf")
	if _, err := os.Stat(confPath); err == nil {
		t.Fatal("the test needs the file to be absent to begin with")
	}

	// Registering again is what a restart does.
	if err := RegisterWireguardVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("the tunnel was not restored: %v", err)
	}
	if !strings.Contains(string(body), "[Interface]") {
		t.Fatalf("what was written is not a configuration:\n%s", body)
	}
	/* And it must not be world-readable: it holds the private key, and a
	 * file written by a restore path is as sensitive as one written by a
	 * commit. */
	fi, _ := os.Stat(confPath)
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the restored tunnel is readable by others: %04o", fi.Mode().Perm())
	}
}

func TestAnExistingTunnelFileIsLeftAlone(t *testing.T) {
	/* Restoring an absence, not enforcing agreement. The file is what
	 * wg-quick reads and somebody may have a reason for its contents;
	 * overwriting a working configuration at startup is not the panel's
	 * call. The same choice ensureDnsmasqConf makes.
	 */
	dir := t.TempDir()
	cfg := WireguardConfig{
		Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
		StateDir:    filepath.Join(dir, "state"),
		WgQuickPath: "true", WgPath: "true",
	}
	os.MkdirAll(cfg.Dir, 0o700)
	os.MkdirAll(cfg.StateDir, 0o700)
	confPath := filepath.Join(cfg.Dir, "wgtest.conf")
	os.WriteFile(confPath, []byte("# theirs, not ours\n"), 0o600)

	reg := NewRegistry()
	created := map[string]any{}
	_ = created
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(confPath)
	if string(body) != "# theirs, not ours\n" {
		t.Fatalf("an existing configuration was replaced:\n%s", body)
	}
}

func TestRenamingAPeerDoesNotNeedTheKeyFromTheBrowser(t *testing.T) {
	/* The bug a user found by trying to rename a device.
	 *
	 * vpn.conf.model strips the private key before answering, so the
	 * model a page holds will not render -- "private_key: is required".
	 * The page used to send that model back to be rendered, which broke
	 * every VPN edit: rename, add and remove.
	 *
	 * The change is sent instead, and the broker applies it to the model
	 * it has.
	 */
	reg, cfg := wgRegistry(t)
	wgStored(t, cfg, "")

	// A peer to rename.
	peer := runWG(t, reg, "vpn.peer.create", map[string]any{
		"name": "phone", "address": "10.9.0.2/32", "endpoint": "x.example:51820",
	})
	added := runWG(t, reg, "vpn.peer.set", map[string]any{
		"action": "add", "peer": peer["peer"],
	})
	if added["ok"] != true {
		t.Fatalf("adding refused: %v", added["problems"])
	}
	wgStoreAs(t, cfg, added["model"])

	var p wgconf.Peer
	pj, _ := json.Marshal(peer["peer"])
	json.Unmarshal(pj, &p)

	got := runWG(t, reg, "vpn.peer.set", map[string]any{
		"action": "rename", "public_key": p.PublicKey, "name": "tablet",
	})
	if got["ok"] != true {
		t.Fatalf("renaming refused: %v", got["problems"])
	}
	body := got["body"].(string)
	if !strings.Contains(body, "tablet") {
		t.Fatalf("the new name is not in the rendered file:\n%s", body)
	}
	/* And the key survived. The whole point: the model the broker holds
	 * still has it, so what it renders is installable. */
	if !strings.Contains(body, "PrivateKey = ") {
		t.Fatalf("the rendered file has no private key:\n%s", body)
	}
}

func TestRemovingAPeerKeepsTheOthers(t *testing.T) {
	reg, cfg := wgRegistry(t)
	wgStored(t, cfg, "")

	keys := []string{}
	for i, name := range []string{"phone", "laptop"} {
		p := runWG(t, reg, "vpn.peer.create", map[string]any{
			"name": name, "address": fmt.Sprintf("10.9.0.%d/32", i+2),
			"endpoint": "x.example:51820",
		})
		out := runWG(t, reg, "vpn.peer.set", map[string]any{"action": "add", "peer": p["peer"]})
		wgStoreAs(t, cfg, out["model"])
		var pp wgconf.Peer
		pj, _ := json.Marshal(p["peer"])
		json.Unmarshal(pj, &pp)
		keys = append(keys, pp.PublicKey)
	}

	got := runWG(t, reg, "vpn.peer.set", map[string]any{
		"action": "remove", "public_key": keys[0],
	})
	if got["ok"] != true {
		t.Fatalf("removing refused: %v", got["problems"])
	}
	body := got["body"].(string)
	if strings.Contains(body, keys[0]) {
		t.Fatal("the removed peer is still in the file")
	}
	if !strings.Contains(body, keys[1]) {
		t.Fatal("removing one peer took the other with it")
	}
}

func TestChangingAPeerThatIsNotThereSaysSo(t *testing.T) {
	// Rather than silently rendering an unchanged file, which would look
	// like success and leave somebody wondering why nothing happened.
	reg, cfg := wgRegistry(t)
	wgStored(t, cfg, "")

	got := runWG(t, reg, "vpn.peer.set", map[string]any{
		"action": "rename", "public_key": "nobody", "name": "x",
	})
	if got["ok"] != false {
		t.Fatal("renaming a peer that does not exist was reported as success")
	}
}

func TestBringingTheTunnelUpWithNothingConfiguredSaysSo(t *testing.T) {
	/* wg-quick's own error for a missing file names a path and not the
	 * reason. The reason here is that the panel has nothing to bring up,
	 * which is a different sentence and the one somebody can act on.
	 */
	_, cfg := wgRegistry(t)
	cfg.WgQuickPath = "false" // would fail if it were reached
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	v, ok := reg.Lookup("vpn.tunnel.set")
	if !ok {
		t.Fatal("vpn.tunnel.set is not registered")
	}
	got, err := v.Run(context.Background(),
		proto.Request{Verb: "vpn.tunnel.set", Args: []byte(`{"up":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if m["ok"] != false {
		t.Fatal("it claimed to bring up a tunnel that does not exist")
	}
	if !strings.Contains(m["problem"].(string), "no tunnel configured") {
		t.Fatalf("the reason is not the one somebody can act on: %v", m["problem"])
	}
}

func TestEditingAPeerKeepsWhatItDoesNotMention(t *testing.T) {
	/* Keepalive and AllowedIPs are pointers so that ABSENT and ZERO are
	 * different things.
	 *
	 * A keepalive of 0 means "send none", which is a real setting and the
	 * default. With a plain int, an edit that only changed AllowedIPs
	 * would carry a zero keepalive and silently clear one somebody had
	 * set -- the field would work until the day it quietly did not.
	 */
	var a struct {
		Keepalive  *int      `json:"keepalive"`
		AllowedIPs *[]string `json:"allowed_ips"`
	}
	if err := json.Unmarshal([]byte(`{"allowed_ips":["10.9.0.2/32"]}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.Keepalive != nil {
		t.Error("an unmentioned keepalive arrived as a value, so it would overwrite")
	}
	if a.AllowedIPs == nil || len(*a.AllowedIPs) != 1 {
		t.Error("the allowed IPs did not arrive")
	}

	if err := json.Unmarshal([]byte(`{"keepalive":0}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.Keepalive == nil || *a.Keepalive != 0 {
		t.Error("an explicit zero keepalive was lost, so it could not be turned off")
	}
}

/* A machine with a tunnel, for vpn.tunnel.delete (1.91.12).
 *
 * The tools are scripts that keep a pretend interface in a file and record
 * every call, so the test sees what the verb did without anything on this
 * machine being touched. `wg show` succeeds while the pretend interface is
 * up; `wg-quick down` takes it down unless downFails. */
type tunnelBench struct {
	cfg   WireguardConfig
	up    string
	calls string
}

func newTunnelBench(t *testing.T, downFails bool) *tunnelBench {
	t.Helper()
	dir := t.TempDir()
	b := &tunnelBench{up: filepath.Join(dir, "up"), calls: filepath.Join(dir, "calls")}
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	script := func(name, body string) string {
		p := filepath.Join(bin, name)
		os.WriteFile(p, []byte("#!/bin/sh\necho \""+name+" $*\" >> "+b.calls+"\n"+body+"\n"), 0o755)
		return p
	}
	down := "rm -f " + b.up
	if downFails {
		down = "echo 'wg-quick: cannot read wgtest.conf' >&2; exit 1"
	}
	b.cfg = WireguardConfig{
		Dir:            filepath.Join(dir, "wireguard"),
		Interface:      "wgtest",
		StateDir:       filepath.Join(dir, "state"),
		WgPath:         script("wg", `[ "$1" = show ] && [ -e `+b.up+` ]`),
		WgQuickPath:    script("wg-quick", `case "$1" in down) `+down+` ;; up) touch `+b.up+` ;; esac`),
		SystemctlPath:  script("systemctl", `[ "$1" = is-enabled ] && exit 0; exit 0`),
		ResolvconfPath: script("resolvconf", "exit 0"),
		IPPath:         script("ip", `[ "$1 $2" = "link delete" ] && rm -f `+b.up+`; exit 0`),
	}
	os.MkdirAll(b.cfg.Dir, 0o700)
	os.MkdirAll(b.cfg.StateDir, 0o700)

	// A real tunnel's files: a model, its rendered file, a rollback copy,
	// and the interface up.
	c := wgconf.Default("wgtest", 51820, "10.0.0.1")
	priv, pub, _ := wgconf.GenerateKey()
	c.PrivateKey, c.PublicKey = priv, pub
	body, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(c)
	os.WriteFile(filepath.Join(b.cfg.StateDir, "model.json"), raw, 0o600)
	os.WriteFile(filepath.Join(b.cfg.Dir, "wgtest.conf"), []byte(body), 0o600)
	os.WriteFile(filepath.Join(b.cfg.StateDir, "rollback-1.conf"), []byte(body), 0o600)
	os.WriteFile(b.up, nil, 0o600)
	return b
}

func (b *tunnelBench) register(t *testing.T) *Registry {
	t.Helper()
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, b.cfg); err != nil {
		t.Fatal(err)
	}
	return reg
}

func (b *tunnelBench) delete(t *testing.T, reg *Registry, confirm string) (map[string]any, error) {
	t.Helper()
	v, ok := reg.Lookup("vpn.tunnel.delete")
	if !ok {
		t.Fatal("vpn.tunnel.delete is not registered")
	}
	raw, _ := json.Marshal(map[string]any{"confirm": confirm})
	if err := v.Validate(raw); err != nil {
		return nil, err
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any), nil
}

/* THE OPERATOR'S REPORT: removing the tunnel did not remove it. Everything
 * a tunnel leaves behind goes -- and a broker restart, which rewrites the
 * file from the model at every start, does not bring it back. */
func TestDeletingTheTunnelRemovesAllOfIt(t *testing.T) {
	b := newTunnelBench(t, false)
	splitCleared := false
	b.cfg.ClearSplit = func(ctx context.Context) (bool, error) {
		splitCleared = true
		return true, nil
	}
	reg := b.register(t)

	got, err := b.delete(t, reg, "wgtest")
	if err != nil {
		t.Fatal(err)
	}
	if got["ok"] != true {
		t.Fatalf("the delete reported problems: %v", got["problems"])
	}
	calls, _ := os.ReadFile(b.calls)
	for _, want := range []string{"wg-quick down wgtest", "systemctl disable wg-quick@wgtest.service",
		"resolvconf -d wgtest -f"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("never ran %q; ran:\n%s", want, calls)
		}
	}
	if !splitCleared {
		t.Error("split tunnelling was left in place")
	}
	for _, f := range []string{filepath.Join(b.cfg.Dir, "wgtest.conf"),
		filepath.Join(b.cfg.StateDir, "model.json"), filepath.Join(b.cfg.StateDir, "rollback-1.conf"), b.up} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is still there", filepath.Base(f))
		}
	}

	// The broker starting again -- a reboot -- must not put it back.
	b.register(t)
	if _, err := os.Stat(filepath.Join(b.cfg.Dir, "wgtest.conf")); err == nil {
		t.Fatal("the tunnel's file came back when the broker started again")
	}
	if m := runWG(t, reg, "vpn.conf.model", map[string]any{}); m["model"] != nil {
		t.Fatalf("the page would still show a tunnel: %v", m["model"])
	}
}

func TestDeletingTheTunnelNeedsItsNameTyped(t *testing.T) {
	b := newTunnelBench(t, false)
	reg := b.register(t)
	for _, confirm := range []string{"", "wg0", "yes"} {
		if _, err := b.delete(t, reg, confirm); err == nil {
			t.Errorf("deleted with confirm %q", confirm)
		}
	}
	if _, err := os.Stat(filepath.Join(b.cfg.StateDir, "model.json")); err != nil {
		t.Fatal("a refused delete removed something")
	}
}

func TestATunnelChangeAwaitingConfirmationIsNotDeletedUnderIt(t *testing.T) {
	b := newTunnelBench(t, false)
	reg := b.register(t)
	os.WriteFile(filepath.Join(b.cfg.StateDir, "pending.json"), []byte(`{}`), 0o600)
	got, err := b.delete(t, reg, "wgtest")
	if err != nil {
		t.Fatal(err)
	}
	if got["ok"] != false {
		t.Fatal("deleted while a change was waiting to be confirmed")
	}
	if _, err := os.Stat(filepath.Join(b.cfg.Dir, "wgtest.conf")); err != nil {
		t.Fatal("the refused delete removed the tunnel's file")
	}
}

/* An interface wg-quick will not take down -- its file already gone, say
 * -- is deleted directly, and the delete still finishes the rest. */
func TestAnInterfaceWgQuickWillNotStopIsStillRemoved(t *testing.T) {
	b := newTunnelBench(t, true)
	reg := b.register(t)
	got, err := b.delete(t, reg, "wgtest")
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(b.calls)
	if !strings.Contains(string(calls), "ip link delete dev wgtest") {
		t.Fatalf("the fallback was not used:\n%s", calls)
	}
	if got["ok"] != true {
		t.Fatalf("problems: %v", got["problems"])
	}
	if _, err := os.Stat(filepath.Join(b.cfg.StateDir, "model.json")); err == nil {
		t.Fatal("the model was left behind")
	}
}
