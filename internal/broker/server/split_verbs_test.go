package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"panel/internal/nftsplit"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"panel/internal/broker/proto"
)

func splitReg(t *testing.T) (*Registry, SplitConfig) {
	t.Helper()
	dir := t.TempDir()

	/* A tunnel that carries everything, because that is the only kind a
	 * device can be routed over -- WireGuard drops a packet whose
	 * destination is in no peer's AllowedIPs, so a default route into a
	 * tunnel carrying two prefixes takes the device off the internet.
	 *
	 * And `Table = off`, because wg-quick would otherwise route
	 * everything itself and the panel refuses to fight it for the
	 * routes. Carrying everything and leaving the routing alone is the
	 * only combination split tunnelling works on -- which is worth the
	 * fixture saying out loud.
	 *
	 * Tests about the REFUSALS build their own narrower configs.
	 */
	conf := filepath.Join(dir, "wg0.conf")
	if err := os.WriteFile(conf, []byte(
		"[Interface]\nTable = off\n\n"+
			"[Peer]\nEndpoint = 203.0.113.7:51820\nAllowedIPs = 0.0.0.0/0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := SplitConfig{
		StateDir:   dir,
		WGConfPath: conf,
		/* `true` for both tools: this tests the verb's decisions, not
		 * whether nft and ip work -- those are covered against the real
		 * binaries elsewhere, and a test that needs to reconfigure the
		 * kernel's routing is a test nobody can run twice. */
		NftPath:     "true",
		IPPath:      "true",
		TunnelIface: "wg0",
		Logger:      log.New(io.Discard, "", 0),
	}
	reg := NewRegistry()
	if err := RegisterSplitVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func splitSet(t *testing.T, reg *Registry, from, args string) map[string]any {
	t.Helper()
	v, ok := reg.Lookup("vpn.split.set")
	if !ok {
		t.Fatal("vpn.split.set is not registered")
	}
	if v.Validate != nil {
		if err := v.Validate(json.RawMessage(args)); err != nil {
			t.Fatalf("validate: %v", err)
		}
	}
	out, err := v.Run(context.Background(), proto.Request{
		Args:  json.RawMessage(args),
		Actor: proto.Actor{User: "robin", RemoteAddr: from},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	m, _ := out.(map[string]any)
	return m
}

func TestSplitRefusesYourOwnAddress(t *testing.T) {
	/* Putting the address the panel is reached from on the list moves
	 * that connection into the tunnel mid-request. If the tunnel is down
	 * or the far end does not route back, the panel becomes unreachable
	 * from the machine that just asked -- and there is no confirm window
	 * here, because nothing else this verb does can lock anybody out.
	 */
	reg, _ := splitReg(t)
	got := splitSet(t, reg, "192.168.50.20:54312",
		`{"enabled":true,"addresses":["192.168.50.20"]}`)

	if ok, _ := got["ok"].(bool); ok {
		t.Fatal("the panel accepted the address it was being reached from")
	}
	probs, _ := got["problems"].([]string)
	if len(probs) == 0 || !strings.Contains(probs[0], "cut this connection") {
		t.Errorf("the refusal does not say why: %v", got["problems"])
	}
}

func TestSplitAcceptsOtherAddresses(t *testing.T) {
	reg, _ := splitReg(t)
	got := splitSet(t, reg, "192.168.50.20:54312",
		`{"enabled":true,"addresses":["192.168.50.30","192.168.50.31"]}`)
	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("a set of other addresses was refused: %v", got["problems"])
	}
}

func TestSplitKeepsTheListWhenTurnedOff(t *testing.T) {
	/* Turning it off should not mean typing every address again when it
	 * goes back on. */
	reg, cfg := splitReg(t)
	splitSet(t, reg, "192.168.50.20:1", `{"enabled":true,"addresses":["10.0.0.5"]}`)
	splitSet(t, reg, "192.168.50.20:1", `{"enabled":false}`)

	m := loadSplit(cfg.StateDir)
	if m.Enabled {
		t.Error("it is still enabled")
	}
	if len(m.Addresses) != 1 || m.Addresses[0] != "10.0.0.5" {
		t.Errorf("the list was lost: %v", m.Addresses)
	}
}

func TestSplitValidateRefusesNonsense(t *testing.T) {
	reg, _ := splitReg(t)
	v, _ := reg.Lookup("vpn.split.set")
	for _, bad := range []string{
		`{"addresses":["not-an-address"]}`,
		`{"addresses":["10.0.0.1; reboot"]}`,
		`[]`,
	} {
		if err := v.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestSplitIsNotAskedToBeConfirmed(t *testing.T) {
	/* It moves OTHER machines' traffic; the panel is reached over a path
	 * this never touches. A countdown here would be the cry-wolf the
	 * pending band exists not to be. */
	reg, _ := splitReg(t)
	got := splitSet(t, reg, "192.168.50.20:1", `{"enabled":true,"addresses":["10.0.0.9"]}`)
	for _, k := range []string{"token", "deadline", "pending"} {
		if _, found := got[k]; found {
			t.Errorf("the reply carries %q, so something expects a confirmation", k)
		}
	}
}

func TestTheTunnelsFarEndIsFoundInTheConfig(t *testing.T) {
	/* Traffic to the VPN server must leave by the UPLINK, not the tunnel.
	 * With AllowedIPs 0.0.0.0/0 this table's default is wg0, so a packet
	 * addressed to the server matches it and is routed into the tunnel it
	 * builds.
	 *
	 * The address comes from the tunnel's own configuration, so a
	 * provider that moves its endpoint is followed rather than leaving an
	 * exception pointing at an address nobody uses.
	 */
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte(
		"[Interface]\nAddress = 10.0.8.3/32\n\n"+
			"[Peer]\nPublicKey = AAAA\nEndpoint = 203.0.113.7:51820\n"+
			"AllowedIPs = 0.0.0.0/0\n"), 0o600)

	cfg := SplitConfig{WGConfPath: conf}
	got := cfg.Endpoints()
	if len(got) != 1 || got[0] != "203.0.113.7" {
		t.Fatalf("endpoints are %v, want [203.0.113.7]", got)
	}
}

func TestNoConfigMeansNoEndpoints(t *testing.T) {
	// Absent rather than guessed: an exception route for an address
	// nobody uses is worse than none.
	cfg := SplitConfig{WGConfPath: filepath.Join(t.TempDir(), "absent.conf")}
	if got := cfg.Endpoints(); len(got) != 0 {
		t.Fatalf("a missing configuration produced %v", got)
	}
}

func TestRouterOnlyStillApplies(t *testing.T) {
	/* Routing this machine over the tunnel with no client selected is a
	 * real configuration -- and the guard used to require a non-empty
	 * address list, so it silently did nothing. */
	reg, cfg := splitReg(t)
	got := splitSet(t, reg, "192.168.50.20:1", `{"enabled":true,"router":true,"addresses":[]}`)
	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("router-only was refused: %v", got["problems"])
	}
	if m := loadSplit(cfg.StateDir); !m.Router {
		t.Error("the router setting was not saved")
	}
}

func TestAMarkedDeviceKeepsItsOwnNetwork(t *testing.T) {
	/* A selected device lost EVERYTHING, including the router itself.
	 *
	 * The marking chain marks every packet from that device -- including
	 * the ones to 192.168.50.1 and to its neighbours -- and table 51820
	 * holds only a default route, so all of it went out the tunnel and
	 * vanished. The device could reach the internet through the VPN and
	 * nothing else at all.
	 *
	 * This asks the KERNEL where each kind of packet would go, which is
	 * the only authority on the question. Skipped where the rules cannot
	 * be installed.
	 */
	ipBin, err := exec.LookPath("ip")
	if err != nil {
		t.Skip("no ip here")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to install a routing rule")
	}
	ctx := context.Background()

	// A connected network to test against, whatever this machine has.
	out, err := exec.Command(ipBin, "route", "show").Output()
	if err != nil {
		t.Skip("no routes")
	}
	var lan, dev string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || !strings.Contains(f[0], "/") || f[1] != "dev" {
			continue
		}
		lan, dev = strings.Split(f[0], "/")[0], f[2]
		break
	}
	if lan == "" {
		t.Skip("no connected network to test against")
	}

	if err := applySplitRouting(ctx, ipBin, "lo", nil); err != nil {
		t.Fatal(err)
	}
	defer clearSplitRouting(ctx, ipBin)

	mark := fmt.Sprintf("0x%x", nftsplit.Mark)

	got, err := exec.Command(ipBin, "route", "get", lan, "mark", mark).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "dev "+dev) {
		t.Errorf("a marked packet to the local network goes %q, not out %s",
			strings.TrimSpace(string(got)), dev)
	}

	got, err = exec.Command(ipBin, "route", "get", "8.8.8.8", "mark", mark).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("table %d", nftsplit.Table)
	if !strings.Contains(string(got), want) {
		t.Errorf("a marked packet to the internet does not reach the tunnel table: %q",
			strings.TrimSpace(string(got)))
	}

	// And an unmarked packet is untouched.
	got, err = exec.Command(ipBin, "route", "get", "8.8.8.8").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), want) {
		t.Errorf("an unmarked packet was diverted to the tunnel: %q",
			strings.TrimSpace(string(got)))
	}
}

func TestRoutingThisMachineNeedsAKnownEndpoint(t *testing.T) {
	/* Without the endpoint the output chain marks WireGuard's own
	 * packets, they are routed into the tunnel they build, and the
	 * machine loses every route at once -- including the one the panel is
	 * reached over. Refused rather than applied and regretted.
	 */
	dir := t.TempDir()
	/* Carries everything, but names no endpoint -- so the tunnel is
	 * usable for devices and this machine still cannot be routed over
	 * it, which is exactly the case being tested. */
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte("[Interface]\nTable = off\n\n[Peer]\nAllowedIPs = 0.0.0.0/0\n"), 0o600)
	cfg := SplitConfig{
		StateDir: dir, NftPath: "true", IPPath: "true",
		TunnelIface: "wg0", WGConfPath: conf,
		Logger: log.New(io.Discard, "", 0),
	}
	reg := NewRegistry()
	if err := RegisterSplitVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	got := splitSet(t, reg, "192.168.50.20:1", `{"enabled":true,"router":true}`)
	if ok, _ := got["ok"].(bool); ok {
		t.Fatal("this machine was routed over a tunnel with no known endpoint")
	}
	probs, _ := got["problems"].([]string)
	if len(probs) == 0 || !strings.Contains(probs[0], "endpoint") {
		t.Errorf("the refusal does not say why: %v", got["problems"])
	}
}

func TestATunnelThatCarriesNothingGeneralIsRefused(t *testing.T) {
	/* The real failure, from a real machine.
	 *
	 *   allowed ips: 10.0.8.0/24, 1.0.0.1/32
	 *
	 * WireGuard routes by cryptokey: a packet handed to wg0 whose
	 * destination is in no peer's AllowedIPs has no peer to encrypt it
	 * for, so the kernel drops it and errors immediately. Table 51820's
	 * default sends EVERYTHING to the tunnel, so every connection from a
	 * selected device failed in about a millisecond.
	 *
	 * The panel installed that route without ever looking at what the
	 * tunnel accepts.
	 */
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	/* `Table = off` so the wg-quick refusal does not fire first -- the
	 * case under test is the NARROW tunnel, and two refusals in the same
	 * fixture means only the first is ever tested. */
	os.WriteFile(conf, []byte(
		"[Interface]\nTable = off\n\n"+
			"[Peer]\nEndpoint = 203.0.113.7:51820\n"+
			"AllowedIPs = 10.0.8.0/24, 1.0.0.1/32\n"), 0o600)

	cfg := SplitConfig{
		StateDir: dir, NftPath: "true", IPPath: "true",
		TunnelIface: "wg0", WGConfPath: conf,
		Logger: log.New(io.Discard, "", 0),
	}
	if cfg.CarriesEverything() {
		t.Fatal("a tunnel carrying two prefixes was read as carrying everything")
	}

	reg := NewRegistry()
	if err := RegisterSplitVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	got := splitSet(t, reg, "192.168.50.20:1",
		`{"enabled":true,"addresses":["192.168.50.30"]}`)

	if ok, _ := got["ok"].(bool); ok {
		t.Fatal("a device was routed into a tunnel that will not carry its traffic")
	}
	probs, _ := got["problems"].([]string)
	if len(probs) == 0 || !strings.Contains(probs[0], "10.0.8.0/24") {
		t.Errorf("the refusal does not name what the tunnel does carry: %v", probs)
	}
}

func TestATunnelWithADefaultIsAccepted(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte(
		"[Interface]\nTable = off\n\n"+
			"[Peer]\nEndpoint = 203.0.113.7:51820\nAllowedIPs = 0.0.0.0/0\n"), 0o600)

	cfg := SplitConfig{
		StateDir: dir, NftPath: "true", IPPath: "true",
		TunnelIface: "wg0", WGConfPath: conf,
		Logger: log.New(io.Discard, "", 0),
	}
	if !cfg.CarriesEverything() {
		t.Fatal("0.0.0.0/0 was not recognised")
	}

	reg := NewRegistry()
	RegisterSplitVerbs(reg, cfg)
	got := splitSet(t, reg, "192.168.50.20:1",
		`{"enabled":true,"addresses":["192.168.50.30"]}`)
	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("a tunnel carrying everything was refused: %v", got["problems"])
	}
}

func TestIPv6DefaultCountsToo(t *testing.T) {
	// ::/0 is the same claim. A prefix of length zero is the definition
	// of "everything" whatever it is written as.
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte("[Peer]\nAllowedIPs = ::/0\n"), 0o600)
	cfg := SplitConfig{WGConfPath: conf}
	if !cfg.CarriesEverything() {
		t.Error("::/0 was not recognised as a default")
	}
}

func TestThePanelSetsTableOffItself(t *testing.T) {
	/* It used to REFUSE and tell somebody to add `Table = off` by hand.
	 * That was the appliance knowing exactly what to do and declining to
	 * do it, on the grounds that the tunnel's file belongs to a different
	 * subject -- a fact about how this is built, not a reason to hand the
	 * user a config file.
	 */
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	/* Real keys, because Render validates and a placeholder would make
	 * this fail for a reason that has nothing to do with routing. */
	const priv = "SmieNwVkuq0apCPJKep7Qb+j+ECJqUbiig1UkOf8Mr4="
	const pub = "f9ilgiN9C15woEPcHdBWVzo+8+J43doKYMSMILJdKys="
	const before = "[Interface]\nPrivateKey = " + priv + "\nAddress = 10.0.8.3/32\n\n" +
		"[Peer]\nPublicKey = " + pub + "\nEndpoint = 203.0.113.7:51820\n" +
		"AllowedIPs = 0.0.0.0/0\n"
	os.WriteFile(conf, []byte(before), 0o600)

	var applied string
	cfg := SplitConfig{
		StateDir: dir, NftPath: "true", IPPath: "true",
		TunnelIface: "wg0", WGConfPath: conf,
		Apply: func(ctx context.Context, body string) error {
			applied = body
			return os.WriteFile(conf, []byte(body), 0o600)
		},
		Logger: log.New(io.Discard, "", 0),
	}
	if !cfg.WgManagesRoutes() {
		t.Fatal("a tunnel with no Table line was read as leaving routing alone")
	}

	reg := NewRegistry()
	RegisterSplitVerbs(reg, cfg)
	got := splitSet(t, reg, "192.168.50.20:1",
		`{"enabled":true,"addresses":["192.168.50.30"]}`)

	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("selecting a device was refused: %v", got["problems"])
	}
	if !strings.Contains(applied, "Table = off") {
		t.Fatalf("the panel did not hand itself the routing:\n%s", applied)
	}

	/* And back again when it is turned off: `off` with no split rules
	 * means nothing goes over the tunnel at all, so the two have to move
	 * together. */
	applied = ""
	got = splitSet(t, reg, "192.168.50.20:1", `{"enabled":false}`)
	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("turning it off was refused: %v", got["problems"])
	}
	if strings.Contains(applied, "Table = off") {
		t.Errorf("the routing was not given back to wg-quick:\n%s", applied)
	}
	if applied == "" {
		t.Error("nothing was applied, so the tunnel still carries nothing")
	}
}

func TestTableOffLetsThePanelRoute(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte(
		"[Interface]\nAddress = 10.0.8.3/32\nTable = off\n\n"+
			"[Peer]\nEndpoint = 203.0.113.7:51820\nAllowedIPs = 0.0.0.0/0\n"), 0o600)

	cfg := SplitConfig{
		StateDir: dir, NftPath: "true", IPPath: "true",
		TunnelIface: "wg0", WGConfPath: conf,
		Logger: log.New(io.Discard, "", 0),
	}
	if cfg.WgManagesRoutes() {
		t.Fatal("Table = off was not recognised")
	}

	reg := NewRegistry()
	RegisterSplitVerbs(reg, cfg)
	got := splitSet(t, reg, "192.168.50.20:1",
		`{"enabled":true,"addresses":["192.168.50.30"]}`)
	if ok, _ := got["ok"].(bool); !ok {
		t.Fatalf("Table = off was still refused: %v", got["problems"])
	}
}

func TestTheSplitTableIsOutsideWgQuicksRange(t *testing.T) {
	/* wg-quick does not use a FIXED table. It starts at 51820 and takes
	 * the first that looks unused.
	 *
	 * This was 51820 -- its own -- and then 51821, "one past it", which
	 * was no better: on a machine where 51820 still held this panel's
	 * older routes, wg-quick moved to 51821 and landed on the number the
	 * panel had just moved to. Two collisions from two choices in the
	 * same neighbourhood.
	 *
	 * So the rule is not "avoid 51820". It is "stay out of the range it
	 * allocates from", which is everything at or above 51820.
	 */
	if nftsplit.Table >= 51820 {
		t.Errorf("table %d is in wg-quick's allocation range; it starts at "+
			"51820 and counts upwards", nftsplit.Table)
	}
	if nftsplit.Mark >= 51820 {
		t.Errorf("mark %#x (%d) is in wg-quick's range", nftsplit.Mark, nftsplit.Mark)
	}
	for _, legacy := range legacyTables {
		if nftsplit.Table == legacy {
			t.Errorf("table %d is one an older version used and now flushes", legacy)
		}
	}
}

func TestSplitRelaxesTheReversePathFilter(t *testing.T) {
	/* A reply from the internet arrives on the tunnel, while the route
	 * back to its source leaves by the uplink -- only MARKED packets use
	 * the tunnel table and a reply carries no mark. Strict reverse-path
	 * filtering discards it ABOVE netfilter, so tcpdump shows the packet
	 * and no firewall counter moves.
	 *
	 * That pair of facts is confusing enough that a user spent a capture
	 * on it. Loose mode accepts a source reachable by any interface,
	 * which it is.
	 */
	const all = "/proc/sys/net/ipv4/conf/all/rp_filter"
	before, err := os.ReadFile(all)
	if err != nil {
		t.Skip("no rp_filter here")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to set a sysctl")
	}
	defer os.WriteFile(all, before, 0o644)

	os.WriteFile(all, []byte("1\n"), 0o644)
	if err := relaxReversePathFilter("", true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(all)
	if strings.TrimSpace(string(got)) != "2" {
		t.Errorf("rp_filter is %q, want 2 -- replies down the tunnel are discarded",
			strings.TrimSpace(string(got)))
	}

	/* And back when split tunnelling is off: this is relaxed for a reason
	 * that no longer applies, and leaving it is leaving a check off. */
	if err := relaxReversePathFilter("", false); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(all)
	if strings.TrimSpace(string(got)) == "2" {
		t.Error("the relaxation outlived the reason for it")
	}
}

func TestTheRoutingIsPutBackWhenItGoesAway(t *testing.T) {
	/* Table 23895's route is `default dev wg0`. When wg0 disappears the
	 * kernel removes it, and nothing used to put it back -- the routing
	 * was applied at broker start and on save, and neither happens when a
	 * tunnel flaps or is restarted by hand.
	 *
	 * Split tunnelling would stop with no error anywhere: selected
	 * devices quietly back on the uplink, discovered weeks later by
	 * checking a public address.
	 *
	 * This tests the CHECK that drives the reconcile rather than waiting
	 * thirty seconds for the ticker.
	 */
	ipBin, err := exec.LookPath("ip")
	if err != nil || os.Geteuid() != 0 {
		t.Skip("needs root and ip")
	}
	ctx := context.Background()
	defer clearSplitRouting(ctx, ipBin)

	if err := applySplitRouting(ctx, ipBin, "lo", nil); err != nil {
		t.Fatal(err)
	}
	haveRule, dev := splitRoutingState(ctx, ipBin)
	if !haveRule || dev != "lo" {
		t.Fatalf("after applying, the state reads rule=%v dev=%q", haveRule, dev)
	}

	// As if the tunnel went away and took the route with it.
	exec.Command(ipBin, "route", "flush", "table",
		strconv.Itoa(nftsplit.Table)).Run()

	haveRule, dev = splitRoutingState(ctx, ipBin)
	if dev == "lo" {
		t.Fatal("the state still reports a route after the table was flushed, " +
			"so the reconcile would never notice")
	}

	// And applying again restores it, which is what the ticker does.
	if err := applySplitRouting(ctx, ipBin, "lo", nil); err != nil {
		t.Fatal(err)
	}
	if _, dev = splitRoutingState(ctx, ipBin); dev != "lo" {
		t.Error("re-applying did not restore the route")
	}
}

/* Deleting the tunnel clears split tunnelling (1.91.12). Its saved choice
 * is what the thirty-second reconcile re-applies, so it has to go -- and
 * the function reports whether there was any, so the delete does not say
 * it removed something that was never there. */
func TestTheTunnelsDeleteCanClearSplitTunnelling(t *testing.T) {
	_, cfg := splitReg(t)
	var clear func(ctx context.Context) (bool, error)
	cfg.ExportClear = func(fn func(ctx context.Context) (bool, error)) { clear = fn }
	if err := RegisterSplitVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if clear == nil {
		t.Fatal("the split subject handed nothing back")
	}
	if err := saveSplit(cfg.StateDir, splitModel{Enabled: true, Addresses: []string{"192.168.50.20"}}); err != nil {
		t.Fatal(err)
	}
	had, err := clear(context.Background())
	if err != nil || !had {
		t.Fatalf("clearing a configured split: had=%v err=%v", had, err)
	}
	if _, err := os.Stat(splitModelPath(cfg.StateDir)); err == nil {
		t.Fatal("the saved choice survived, so the reconcile would put it back")
	}
	if had, err := clear(context.Background()); err != nil || had {
		t.Fatalf("clearing nothing: had=%v err=%v", had, err)
	}
}
