package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
	"panel/internal/wgconf"
	"panel/internal/wgstate"
)

/* The VPN as an optional module (1.92.0).
 *
 * The first module that can be switched off, so the first one that had to
 * answer: what does "off" mean for something that runs? For the VPN it
 * means the tunnel is down. A disabled module whose tunnel stays up would
 * be a service accepting peers from the internet with no page anywhere
 * that shows it -- worse than either on or off.
 *
 * Disabling:
 *   - is refused while a change to the tunnel awaits confirmation, for the
 *     reason vpn.tunnel.delete refuses: the rollback timer would bring the
 *     tunnel back up behind the module's back;
 *   - is refused when the request arrived THROUGH the tunnel. That session
 *     is carried by the thing being turned off, and nothing could confirm
 *     or undo it afterwards: the property commit-confirm protects, held
 *     here by refusing rather than by a timer;
 *   - takes split tunnelling out of the kernel (keeping the choice), then
 *     the tunnel down, and remembers whether it was up.
 *
 * Enabling brings the tunnel back up if it was up when the module was
 * disabled, and split tunnelling with it. The configuration, keys, peers
 * and split choice are never touched: enabling again restores the VPN as
 * it was, which is what design/appliances.md asks of every module.
 */
type vpnModule struct {
	cfg      WireguardConfig
	mgr      *CommitManager
	confPath string
	wgQuick  string
	wgBin    string
}

// The marker says the tunnel was up when the module was disabled, so
// enabling knows to bring it back. A file, because the broker may restart
// -- the machine may reboot -- between the two.
func (v vpnModule) resumeMarker() string {
	return filepath.Join(v.cfg.StateDir, "resume-on-enable")
}

/* downMarker says somebody took the tunnel down (vpn.tunnel.set), so it is
 * not brought up at the next start (1.134.0, decision 182). It stands
 * only while it is newer than the tunnel's configuration: a change
 * applied since brought the tunnel up with it. */
func (v vpnModule) downMarker() string {
	return filepath.Join(v.cfg.StateDir, "down-by-person")
}

func (v vpnModule) recordDown(down bool) {
	if !down {
		if err := os.Remove(v.downMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
			v.cfg.Logger.Printf("WARNING: %v", err)
		}
		return
	}
	if err := os.WriteFile(v.downMarker(), []byte("down\n"), 0o600); err != nil {
		v.cfg.Logger.Printf("WARNING: the tunnel was taken down, and that could not be recorded, so it comes up at the next start: %v", err)
	}
}

func (v vpnModule) heldDown() bool {
	m, err := os.Stat(v.downMarker())
	if err != nil {
		return false
	}
	c, err := os.Stat(v.confPath)
	return err != nil || !m.ModTime().Before(c.ModTime())
}

/* upAtStart brings the tunnel up when the broker starts (1.134.0,
 * decision 182). Until then nothing did: the panel brought it up only
 * when a change was applied or the VPN page's switch was pressed, and
 * never enables wg-quick@ (deleteTunnel's comment), so after a restart the tunnel
 * stayed down -- the operator's router, which dials out to a server, came
 * back without it. Tried until it is up, or no longer wanted: at boot the
 * uplink, and the name of the server, may not be there for a while. */
func (v vpnModule) upAtStart(ctx context.Context) {
	every := v.cfg.UpRetry
	if every <= 0 {
		every = 30 * time.Second
	}
	said := false
	for tries := 0; ; tries++ {
		if v.cfg.Gate != nil && !v.cfg.Gate.Enabled("vpn") {
			return
		}
		if _, err := os.Stat(v.confPath); err != nil || v.heldDown() || v.isUp(ctx) {
			if tries == 0 && v.heldDown() {
				v.cfg.Logger.Printf("tunnel %s stays down at start: it was taken down on the VPN page", v.cfg.Interface)
			}
			return
		}
		argv := outside([]string{v.wgQuick, "up", v.cfg.Interface})
		out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
		if err == nil {
			v.cfg.Logger.Printf("tunnel %s brought up at start", v.cfg.Interface)
			if v.cfg.ResumeSplit != nil {
				if err := v.cfg.ResumeSplit(ctx); err != nil {
					v.cfg.Logger.Printf("WARNING: VPN: split tunnelling did not apply: %v", err)
				}
			}
			if v.cfg.Gate != nil {
				v.cfg.Gate.Changed(ctx, "the VPN tunnel came up at start", "")
			}
			return
		}
		/* wg-quick does not unwind a failed up: an interface it made is
		 * left, which the next look would take for a tunnel that is up. */
		if v.isUp(ctx) {
			v.down(ctx)
		}
		if !said {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = err.Error()
			}
			v.cfg.Logger.Printf("tunnel %s did not come up at start, trying again every %s: %s", v.cfg.Interface, every, msg)
			said = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (v vpnModule) isUp(ctx context.Context) bool {
	return exec.CommandContext(ctx, v.wgBin, "show", v.cfg.Interface).Run() == nil
}

// vpnActiveWindow is the page's own: one rekey plus slack.
const vpnActiveWindow = 3 * time.Minute

func (v vpnModule) hooks() ModuleHooks {
	return ModuleHooks{
		Effect:       v.effect,
		CheckDisable: v.checkDisable,
		Disable:      v.disable,
		Enable:       v.enable,
		Purge:        v.purge,
		Ports:        v.ports,
	}
}

/* ports is the tunnel's listen port while it is up and listening
 * (review M10 and its follow-up, 1.96.0): on a device that is not a router
 * the base firewall opens it, as a router's own rules did. Asked of
 * WireGuard, not read from the file: a port written there that the tunnel
 * could not take -- because another service holds it -- or a change not yet
 * confirmed would otherwise open somebody else's service to the network.
 * A tunnel that only dials out listens on a random port nobody needs to
 * reach, and gets none. */
func (v vpnModule) ports() []nftconf.HostService {
	if v.dialsOutOnly() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, v.wgBin, "show", v.cfg.Interface, "listen-port").Output()
	if err != nil {
		return nil
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || port <= 0 || port > 65535 {
		return nil
	}
	return []nftconf.HostService{{Module: "vpn", Name: "WireGuard", Proto: "udp",
		Port: strconv.Itoa(port), Scope: "anywhere"}}
}

// dialsOutOnly says the configured tunnel names no listen port of its own.
func (v vpnModule) dialsOutOnly() bool {
	b, err := os.ReadFile(v.confPath)
	if err != nil {
		return true
	}
	// Whether the file names one, even if something else in it is wrong.
	p, _ := wgconf.Parse(string(b))
	return p == nil || p.Config.ListenPort <= 0
}

func (v vpnModule) purge(ctx context.Context) (string, error) {
	removed, problems := deleteTunnel(ctx, v.cfg, v.mgr, v.confPath, v.wgQuick, v.wgBin)
	if len(problems) > 0 {
		return strings.Join(removed, ", "), errors.New(strings.Join(problems, "; "))
	}
	if len(removed) == 0 {
		return "there was no tunnel configured", nil
	}
	return strings.Join(removed, ", "), nil
}

func (v vpnModule) effect(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, v.wgBin, "show", v.cfg.Interface, "dump").Output()
	if err != nil {
		return ""
	}
	st := wgstate.ParseDump(v.cfg.Interface, string(out))
	active := 0
	for _, p := range st.Peers {
		if p.ConnectedWithin(vpnActiveWindow) {
			active++
		}
	}
	switch active {
	case 0:
		return "The tunnel is up. Disabling VPN takes it down; enabling it again brings it back."
	case 1:
		return "The tunnel is up and 1 device is using it. Disabling VPN takes it down " +
			"and that device loses it until VPN is enabled again."
	default:
		return fmt.Sprintf("The tunnel is up and %d devices are using it. Disabling VPN "+
			"takes it down and they lose it until VPN is enabled again.", active)
	}
}

func (v vpnModule) checkDisable(ctx context.Context, actor proto.Actor) string {
	if v.mgr != nil {
		if _, err := os.Stat(v.mgr.pendingPath()); err == nil {
			return "a change to the tunnel is waiting to be confirmed; keep it or put it back first"
		}
	}
	if !v.isUp(ctx) {
		return ""
	}
	if through, addr := v.arrivedThroughTunnel(ctx, actor.RemoteAddr); through {
		return cutOffProblem("disabling VPN", addr)
	}
	return ""
}

/* arrivedThroughTunnel is whether this machine's reply to an address
 * goes through the tunnel -- whether taking the tunnel down cuts it off.
 *
 * The kernel is asked first (1.92.7). Until then this read address ranges
 * from the stored model: the tunnel's own prefix, and each peer's
 * AllowedIPs, skipping a default route. That works for a server whose
 * peers are its clients, and says nothing when this machine is the
 * CLIENT: the operator's Pi holds 10.0.5.101/32 and its one peer, the
 * server, is allowed 0.0.0.0/0. The laptop at 10.0.5.134 on the far side
 * matched neither range, the disable went ahead, and it cut them off.
 * Which way the reply goes is the question itself, and only the routing
 * table can answer it -- policy rules, wg-quick's table and all.
 *
 * The ranges stay as a second answer, for when the kernel cannot be
 * asked. The model, not `ip addr`, because it is what the panel set.
 */
func (v vpnModule) arrivedThroughTunnel(ctx context.Context, remote string) (bool, string) {
	addr, ok := parseRemote(remote)
	if !ok {
		return false, ""
	}
	routeVia := v.cfg.RouteVia
	if routeVia == nil {
		routeVia = v.kernelRoute
	}
	if dev, err := routeVia(ctx, addr); err == nil {
		if dev == v.cfg.Interface {
			return true, addr.String()
		}
	} else {
		v.cfg.Logger.Printf("WARNING: could not ask which way a reply to %s goes: %v; "+
			"judging by the tunnel's addresses alone", addr, err)
	}
	if v.mgr == nil {
		return false, ""
	}
	model, err := loadWGModel(v.mgr)
	if err != nil {
		return false, ""
	}
	prefixes := append([]string{}, model.Addresses...)
	for _, p := range model.Peers {
		prefixes = append(prefixes, p.AllowedIPs...)
	}
	for _, a := range prefixes {
		p, err := netip.ParsePrefix(strings.TrimSpace(a))
		if err != nil || p.Bits() == 0 {
			continue
		}
		if p.Masked().Contains(addr) {
			return true, addr.String()
		}
	}
	return false, ""
}

// kernelRoute is `ip route get ADDR`'s "dev": the interface a reply leaves by.
func (v vpnModule) kernelRoute(ctx context.Context, addr netip.Addr) (string, error) {
	ip := v.cfg.IPPath
	if ip == "" {
		ip = "ip"
	}
	out, err := exec.CommandContext(ctx, ip, "-o", "route", "get", addr.String()).Output()
	if err != nil {
		return "", err
	}
	return routeDev(string(out))
}

// routeDev reads the "dev" out of one line of `ip route get`.
func routeDev(line string) (string, error) {
	f := strings.Fields(line)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "dev" {
			return f[i+1], nil
		}
	}
	return "", fmt.Errorf("no interface in %q", strings.TrimSpace(line))
}

// cutOffProblem is the refusal for anything that takes the tunnel away from
// a session it carries: disabling the VPN, taking it down, deleting it.
func cutOffProblem(doing, addr string) string {
	return fmt.Sprintf("you are connected through this tunnel (from %s), so %s "+
		"would cut you off with nothing able to undo it; do it from the local "+
		"network instead", addr, doing)
}

// parseRemote takes an address with or without a port.
func parseRemote(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		if a, err := netip.ParseAddr(host); err == nil {
			return a.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

func (v vpnModule) disable(ctx context.Context) error {
	wasUp := v.isUp(ctx)
	if wasUp {
		// Written first: a broker that dies half-way still knows to bring
		// the tunnel back when the module is enabled.
		if err := os.MkdirAll(v.cfg.StateDir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(v.resumeMarker(), []byte("up\n"), 0o600); err != nil {
			return err
		}
	}
	// Split tunnelling first: it routes into the interface.
	if v.cfg.PauseSplit != nil {
		if err := v.cfg.PauseSplit(ctx); err != nil {
			v.cfg.Logger.Printf("WARNING: disabling VPN: split tunnelling: %v", err)
		}
	}
	if !wasUp {
		return nil
	}
	if err := v.down(ctx); err != nil {
		// Left as it was: the module stays enabled, so put split back.
		os.Remove(v.resumeMarker())
		if v.cfg.ResumeSplit != nil {
			v.cfg.ResumeSplit(ctx)
		}
		return err
	}
	/* Once more, now the tunnel is gone: a reconcile pass that read the
	 * module as enabled just before the disable began could have put the
	 * split rules back between the pause above and the take-down. */
	if v.cfg.PauseSplit != nil {
		v.cfg.PauseSplit(ctx)
	}
	v.cfg.Logger.Printf("VPN disabled: tunnel %s taken down; its configuration is kept",
		v.cfg.Interface)
	return nil
}

// down takes the interface down, falling back to deleting the link as
// vpn.tunnel.delete does, and says so if it is still there.
func (v vpnModule) down(ctx context.Context) error {
	argv := outside([]string{v.wgQuick, "down", v.cfg.Interface})
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	if err != nil && v.isUp(ctx) {
		ip := v.cfg.IPPath
		if ip == "" {
			ip = "ip"
		}
		exec.CommandContext(ctx, ip, "link", "delete", "dev", v.cfg.Interface).Run()
	}
	if v.isUp(ctx) {
		msg := strings.TrimSpace(string(out))
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return fmt.Errorf("the tunnel is still up: %s", msg)
	}
	return nil
}

func (v vpnModule) enable(ctx context.Context) string {
	var problem string
	if _, err := os.Stat(v.resumeMarker()); err == nil {
		if _, err := os.Stat(v.confPath); err != nil {
			// Nothing to bring up; the marker is stale.
		} else if !v.isUp(ctx) {
			argv := outside([]string{v.wgQuick, "up", v.cfg.Interface})
			out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
			if err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				problem = "the tunnel did not come back up: " + msg
			} else {
				v.cfg.Logger.Printf("VPN enabled: tunnel %s brought back up", v.cfg.Interface)
			}
		}
		if err := os.Remove(v.resumeMarker()); err != nil && !errors.Is(err, os.ErrNotExist) {
			v.cfg.Logger.Printf("WARNING: %v", err)
		}
	}
	if v.cfg.ResumeSplit != nil {
		if err := v.cfg.ResumeSplit(ctx); err != nil {
			if problem != "" {
				problem += "; "
			}
			problem += "split tunnelling did not apply: " + err.Error()
		}
	}
	return problem
}

/* holdDownIfDisabled runs at broker start.
 *
 * A tunnel can come up without the panel: a wg-quick@ unit enabled by
 * hand before the panel managed the tunnel, or somebody at a shell. While
 * the module is disabled the panel's word is that there is no VPN, so the
 * tunnel is taken down and the log says why. The resume marker is not
 * touched: whether to bring it back is still decided by how it was when
 * the module was disabled.
 */
func (v vpnModule) holdDownIfDisabled(ctx context.Context) {
	/* Enabled, with the resume marker still there: the broker stopped
	 * between recording "enabled" and bringing the tunnel back, or
	 * between taking it down and recording "disabled". Either way the
	 * record says on, so finish the enable. */
	if v.cfg.Gate.Enabled("vpn") {
		if _, err := os.Stat(v.resumeMarker()); err == nil {
			v.cfg.Logger.Printf("the VPN is enabled and was left half-way; bringing the tunnel back")
			if problem := v.enable(ctx); problem != "" {
				v.cfg.Logger.Printf("WARNING: VPN: %s", problem)
			}
		}
		return
	}
	if !v.isUp(ctx) {
		return
	}
	if err := v.down(ctx); err != nil {
		v.cfg.Logger.Printf("WARNING: the VPN module is disabled and tunnel %s is up, "+
			"and taking it down failed: %v", v.cfg.Interface, err)
		return
	}
	v.cfg.Logger.Printf("the VPN module is disabled, so tunnel %s, which was up, "+
		"was taken down", v.cfg.Interface)
}
