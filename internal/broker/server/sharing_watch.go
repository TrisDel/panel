package server

/* Sharing the connection, kept (1.208.0; design/appliances.md, decisions
 * 425-427).
 *
 * The operator's internet dropped, again and again, and a restart "fixed"
 * it. His router's nat table had an empty postrouting chain: no masquerade,
 * so every device's connection left with its 192.168.10.x address and
 * nothing came back. wan_iface was empty -- the uplink found from the
 * default route -- and a ruleset rendered while there was no default route
 * (at boot, before dhcpcd's lease; a DHCP hiccup; the link flapping) left
 * the share out, and the Isolated network's way out with it. Nothing
 * rendered it again when the route came back. Whether a restart came up
 * with NAT or without was a race against dhcpcd.
 *
 * Three things, each enough on a good day:
 *
 *   - the uplink last seen is remembered (rememberUplink), on disk, and
 *     used while there is no default route: `oifname "wan0" masquerade`
 *     is harmless while wan0 is down and works the moment it is back;
 *   - every 30 seconds the ruleset is rendered and installed again when
 *     it differs (reconcileHost), and the kernel's own nat table is read:
 *     no masquerade out of the uplink while sharing is on, and the file
 *     is loaded again (watchSharing);
 *   - core.sharing.state says so, for the health check and Activity.
 */

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

var uplinkMemo = struct {
	sync.Mutex
	last map[string]string // by file; "" for none on disk
	read map[string]bool
}{last: map[string]string{}, read: map[string]bool{}}

/* rememberUplink is the uplink: the default route's interface when there
 * is one -- kept, on disk -- or the one kept when there isn't. The tunnel
 * is never kept as the uplink: a VPN that takes the default route is not
 * the way the tunnel itself leaves. */
func (cfg FirewallConfig) rememberUplink(cur string) string {
	path := ""
	if cfg.StateDir != "" {
		path = filepath.Join(cfg.StateDir, "uplink")
	}
	uplinkMemo.Lock()
	defer uplinkMemo.Unlock()
	if !uplinkMemo.read[path] {
		uplinkMemo.read[path] = true
		if path != "" {
			if b, err := os.ReadFile(path); err == nil {
				if v := strings.TrimSpace(string(b)); ifaceNameRE.MatchString(v) {
					uplinkMemo.last[path] = v
				}
			}
		}
	}
	if cur != "" {
		if !cfg.isTunnel(cur) && cur != uplinkMemo.last[path] && ifaceNameRE.MatchString(cur) {
			uplinkMemo.last[path] = cur
			if path != "" {
				os.WriteFile(path, []byte(cur+"\n"), 0o600)
			}
		}
		return cur
	}
	return uplinkMemo.last[path]
}

// sharingWatch is what the watch found last, for core.sharing.state.
var sharingWatch = struct {
	sync.Mutex
	restoredAt time.Time
	why        string
	restores   int
}{}

// liveMasquerade says whether the kernel's nat table masquerades out of uplink; nil when it can't be read.
func liveMasquerade(ctx context.Context, nft, uplink string) *bool {
	out, err := exec.CommandContext(ctx, nft, "list", "chain", "inet", "nat", "postrouting").Output()
	if err != nil {
		f := false
		if strings.Contains(err.Error(), "No such file") {
			return &f // no nat table at all: nothing is shared
		}
		return nil
	}
	ok := strings.Contains(string(out), `oifname "`+uplink+`" masquerade`)
	return &ok
}

/* sharingWanted is the uplink the connection should be shared out of now;
 * "" when it shouldn't be (not a router, sharing off, no model, no uplink
 * ever seen). */
func sharingWanted(ctx context.Context, mgr *CommitManager, cfg FirewallConfig) string {
	if cfg.routerOff() || installedMode(cfg.ConfPath) != "router" {
		return ""
	}
	rs, err := loadModel(mgr)
	if err != nil || rs == nil || !rs.SharesConnection() {
		return ""
	}
	return cfg.uplink(ctx)
}

/* watchSharing looks every 30 seconds: the ruleset rendered and put in
 * again when it differs, and the kernel's masquerade read -- missing, the
 * file is loaded again. Not while a change awaits confirmation or Router
 * is being switched (busy). */
func watchSharing(mgr *CommitManager, cfg FirewallConfig, busy func() bool, nft string, every time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	for {
		time.Sleep(every)
		checkSharing(mgr, cfg, busy, nft)
	}
}

// checkSharing is one look; what it did, "" for nothing.
func checkSharing(mgr *CommitManager, cfg FirewallConfig, busy func() bool, nft string) string {
	if mgr.Pending() != nil || (busy != nil && busy()) {
		return ""
	}
	reconcileHost(mgr, cfg, "the firewall checked", busy)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	uplink := sharingWanted(ctx, mgr, cfg)
	if uplink == "" {
		return ""
	}
	live := liveMasquerade(ctx, nft, uplink)
	if live == nil || *live {
		return ""
	}
	why := "the connection wasn't shared: no NAT out of " + uplink
	if out, err := exec.CommandContext(ctx, nft, "-f", cfg.ConfPath).CombinedOutput(); err != nil {
		cfg.Logger.Printf("WARNING: %s, and loading %s again failed: %v: %s", why, cfg.ConfPath, err, strings.TrimSpace(string(out)))
		return ""
	}
	if again := liveMasquerade(ctx, nft, uplink); again == nil || !*again {
		cfg.Logger.Printf("WARNING: %s, and the firewall loaded again still has none", why)
		return ""
	}
	sharingWatch.Lock()
	sharingWatch.restoredAt, sharingWatch.why = time.Now(), why
	sharingWatch.restores++
	sharingWatch.Unlock()
	cfg.Logger.Printf("WARNING: %s; the firewall loaded again", why)
	return why
}

// registerSharingState adds core.sharing.state.
func registerSharingState(reg *Registry, mgr *CommitManager, cfg FirewallConfig, nft string) {
	reg.Add(&Verb{
		Name: "core.sharing.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "Whether the connection is shared as it should be: the uplink, the kernel's NAT out of it, and the last time it was put back.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out := map[string]any{"router": !cfg.routerOff()}
			uplink := sharingWanted(ctx, mgr, cfg)
			out["sharing"] = uplink != ""
			if uplink != "" {
				out["uplink"] = uplink
				if live := liveMasquerade(ctx, nft, uplink); live != nil {
					out["nat"] = *live
				}
				out["pending"] = mgr.Pending() != nil
			}
			sharingWatch.Lock()
			if !sharingWatch.restoredAt.IsZero() {
				out["restored_at"] = sharingWatch.restoredAt.Unix()
				out["restored_why"] = sharingWatch.why
				out["restores"] = sharingWatch.restores
			}
			sharingWatch.Unlock()
			return out, nil
		},
	})
}
