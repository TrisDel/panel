package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"panel/internal/durable"
)

/* Restoring, on the upgrade model.
 *
 * # WHY IT DOES NOT RELOAD ANYTHING
 *
 * A restore writes FILES and asks for a restart. It does not load a
 * ruleset, restart dnsmasq or reconfigure the tunnel, and that is the
 * design rather than a shortcut.
 *
 * The panel already re-establishes everything from its models at startup:
 * ensureRuleset renders and loads the firewall, ensureDnsmasqConf checks
 * the dnsmasq configuration against its model, ensureWireguardConf does the
 * same for the tunnel. Those paths are years old and run on every boot.
 * Writing the models and restarting uses them; reloading each service by
 * hand would be a second implementation of the same thing, live, on a
 * machine mid-restore.
 *
 * It also makes the failure mode the one the panel already survives. A
 * restore that leaves bad models behind is a machine that will not start
 * properly -- which is exactly what NoteBoot was built for, and the same
 * second-boot rule can undo it.
 *
 * # ONE WINDOW FOR EVERYTHING
 *
 * A restore changes the firewall, DHCP, DNS, the tunnel and the accounts
 * at once. Per-subject commit-confirm protects one at a time, so it cannot
 * cover this: five nested countdowns with five tokens is not a safety
 * mechanism, it is a puzzle. One snapshot and one marker instead, with the
 * whole restore as the unit.
 *
 * # THE SNAPSHOT IS PLAIN FILES
 *
 * Not an encrypted archive, and not a contradiction of the rule that every
 * backup is encrypted. An automatic revert -- the timer expiring, or the
 * init script deciding at the second boot -- has nobody present to type a
 * passphrase. The archive is encrypted because it LEAVES the machine; the
 * snapshot never does, and is a copy of files already on that disk with the
 * same permissions.
 */

// RestoreState is the marker written while a restore waits to be confirmed.
type RestoreState struct {
	From      string    `json:"from"`
	StartedAt time.Time `json:"started_at"`
	Deadline  time.Time `json:"deadline"`
	Actor     string    `json:"actor,omitempty"`
	// Boots counts starts since the restore, for the same reason
	// upgrade.NoteBoot counts them: the restart that completes a restore
	// is expected, and a SECOND one with the marker still there means
	// nobody confirmed.
	Boots int `json:"boots"`
	// Wrote names what was replaced, so a revert knows what to put back
	// and a reader knows what changed.
	Wrote []string `json:"wrote,omitempty"`
}

// RestoreConfig is where a restore keeps its working state.
type RestoreConfig struct {
	// WorkDir holds the snapshot and the marker. Root-only.
	WorkDir string
}

func (c RestoreConfig) snapshotDir() string { return filepath.Join(c.WorkDir, "snapshot") }
func (c RestoreConfig) markerPath() string  { return filepath.Join(c.WorkDir, "restore.json") }

/* parts maps a name in the snapshot to the live path it came from.
 *
 * Named rather than positional so the snapshot directory is readable by
 * somebody looking at a machine in trouble, which is when they will.
 */
func parts(src Sources) map[string]string {
	out := map[string]string{
		"panel.conf":     src.PanelConf,
		"firewall.json":  src.FirewallModel,
		"dhcp.json":      src.DHCPModel,
		"wireguard.conf": src.WireGuardConf,
	}
	// The household's and the devices' files (1.203.0), kept and put back like the rest.
	for _, f := range StateFiles {
		if p := src.State[f.Name]; p != "" {
			out["state-"+f.Name] = p
		}
	}
	return out
}

/* ApplyRestore writes a backup's contents over this machine's, keeping a
 * copy of what it replaced.
 *
 * `lanIface`, when given, replaces the one in the backup's panel.conf --
 * the answer to the question the preview asks when the backup's LAN
 * interface does not exist here. Empty leaves the backup's own value
 * alone.
 *
 * The snapshot is taken FIRST and the marker written BEFORE anything is
 * overwritten, so a failure part-way is recoverable: the marker existing
 * with a snapshot beside it is what tells a later boot there is something
 * to undo.
 */
func ApplyRestore(c *Contents, src Sources, rc RestoreConfig, lanIface, actor string,
	window time.Duration, plan *ModulePlan) (*RestoreState, error) {
	return ApplyRestorePorts(c, src, rc, Ports{Lan: lanIface}, actor, window, plan)
}

/* Ports are the preview's answers about this machine's ports (1.203.0):
 * Lan, the LAN when the backup's isn't here; Wan, the internet's when the
 * backup's isn't here -- WanAuto to leave it to the default route. Empty
 * leaves the backup's own. */
type Ports struct{ Lan, Wan string }

// ApplyRestorePorts is ApplyRestore with both ports' answers.
func ApplyRestorePorts(c *Contents, src Sources, rc RestoreConfig, ports Ports, actor string,
	window time.Duration, plan *ModulePlan) (*RestoreState, error) {
	lanIface := ports.Lan
	if c == nil {
		return nil, errors.New("there is nothing to restore")
	}
	if rc.WorkDir == "" {
		return nil, errors.New("no working directory is configured for restores")
	}
	if err := os.MkdirAll(rc.WorkDir, 0o700); err != nil {
		return nil, err
	}
	/* One at a time. A restore started while another is unconfirmed would
	 * snapshot the half-restored machine as the thing to go back to, which
	 * makes the safety net a copy of the problem. */
	if st, _ := ReadRestoreState(rc); st != nil {
		return nil, fmt.Errorf("a restore from %s is already waiting to be "+
			"confirmed; confirm or undo it first", st.From)
	}

	if err := snapshot(src, rc); err != nil {
		return nil, fmt.Errorf("keeping a copy of the current settings: %w", err)
	}

	st := &RestoreState{
		From: c.Host, StartedAt: time.Now(),
		Deadline: time.Now().Add(window), Actor: actor,
	}

	body := c.PanelConf
	if lanIface != "" && body != "" {
		body = withLanIface(body, lanIface)
	}
	if ports.Wan != "" && body != "" {
		body = withWanIface(body, ports.Wan)
	}
	/* The DHCP model names the LAN it was made for (1.203.0): with a new
	 * LAN chosen, it serves that one -- else dnsmasq answers on a port
	 * this machine doesn't have, when Router is already on here and
	 * nothing switches it on to move it (FollowLAN). */
	dhcpModel := string(c.DHCPModel)
	if lanIface != "" && len(c.DHCPModel) > 0 {
		var m map[string]any
		if json.Unmarshal(c.DHCPModel, &m) == nil {
			if _, ok := m["interface"]; ok {
				m["interface"] = lanIface
				if b, err := json.Marshal(m); err == nil {
					dhcpModel = string(b)
				}
			}
		}
	}
	write := func(name, path, content string) error {
		if path == "" || content == "" {
			/* Nothing in the backup for this part. Left alone rather than
			 * emptied: a backup taken on a machine with no VPN must not
			 * delete the VPN on a machine that has one. The preview says
			 * so before anybody gets here. */
			return nil
		}
		/* Its directory made where it isn't there (1.203.0): a new
		 * machine restored before Router was ever switched on has no
		 * firewall or DHCP directory yet. Root-only, as the broker's
		 * commit manager makes them. */
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return err
		}
		st.Wrote = append(st.Wrote, name)
		return nil
	}

	if err := writeState(rc, st); err != nil {
		return nil, err
	}
	/* The modules are switched by the broker after the restart (decision
	 * 225), from this plan; written before the files so an undo always
	 * finds it. Named in Wrote only when it changes something. */
	if plan != nil {
		if err := SaveModulePlan(rc, plan); err != nil {
			return nil, fmt.Errorf("keeping which modules to switch: %w", err)
		}
		for id, want := range plan.Want {
			if plan.Before[id] != want {
				st.Wrote = append(st.Wrote, "which modules are on")
				break
			}
		}
	}
	if err := write("panel.conf", src.PanelConf, body); err != nil {
		return nil, err
	}
	if err := write("firewall model", src.FirewallModel, string(c.FirewallModel)); err != nil {
		return nil, err
	}
	if err := write("DHCP and DNS model", src.DHCPModel, dhcpModel); err != nil {
		return nil, err
	}
	if err := write("WireGuard configuration", src.WireGuardConf, c.WireGuardConf); err != nil {
		return nil, err
	}
	/* The household's and the devices' files (1.203.0): each the backup
	 * has, where this machine keeps it, with its owner's mode -- its
	 * directory made on a machine that never had one. One the backup
	 * doesn't have is left alone, as above. */
	for _, f := range StateFiles {
		body, path := c.State[f.Name], src.State[f.Name]
		if len(body) == 0 || path == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := durable.WriteFile(path, body, f.Mode); err != nil {
			return nil, err
		}
		st.Wrote = append(st.Wrote, f.Label)
	}
	// Rewritten with what was actually replaced.
	if err := writeState(rc, st); err != nil {
		return nil, err
	}
	return st, nil
}

// ConfirmRestore keeps it, so nothing will undo it.
func ConfirmRestore(rc RestoreConfig) error {
	if _, err := ReadRestoreState(rc); err != nil {
		return err
	}
	/* The marker goes and the snapshot STAYS. Symmetry with RollBack: the
	 * reason somebody confirms is usually "seems fine so far", and seems
	 * fine turns out wrong a day later. Keeping the snapshot means undoing
	 * a confirmed restore remains possible. */
	if err := os.Remove(rc.markerPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

/* UndoRestore puts the snapshot back.
 *
 * Called from three places that cannot see each other: the panel when
 * somebody asks, the timer when nobody confirms, and the init script when
 * a second boot finds the marker still there. All three end here so there
 * is one description of what undoing means.
 */
func UndoRestore(src Sources, rc RestoreConfig) error {
	dir := rc.snapshotDir()
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("there is no snapshot to go back to: %w", err)
	}
	for name, path := range parts(src) {
		if path == "" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			/* Not in the snapshot means it did not exist before the
			 * restore. Removed rather than left: leaving it would keep a
			 * file the restore introduced, which is not "back to how it
			 * was". */
			os.Remove(path)
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			return err
		}
	}
	/* The modules go back the way they came: the broker switches them,
	 * now if it is running, or when it next starts (decision 225). */
	if err := planUndo(rc); err != nil {
		return fmt.Errorf("marking the modules to be switched back: %w", err)
	}
	if err := os.Remove(rc.markerPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ReadRestoreState returns the pending restore, or nil when there is none.
func ReadRestoreState(rc RestoreConfig) (*RestoreState, error) {
	b, err := os.ReadFile(rc.markerPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st RestoreState
	if err := json.Unmarshal(b, &st); err != nil {
		/* A marker that cannot be read is treated as a restore in
		 * progress, not as none: the safe reading of "something is here
		 * and I cannot tell what" is that an undo may be owed. The same
		 * stance upgrade.ReadState takes. */
		return &RestoreState{From: "unknown"}, nil
	}
	return &st, nil
}

/* NoteRestoreBoot records a start and says whether the restore should be
 * undone.
 *
 * The rule, and it is upgrade.NoteBoot's: the restart that completes a
 * restore is expected, so one boot decides nothing. A SECOND boot with the
 * marker still there means nobody was able to confirm -- which is what a
 * restore that stops the panel working looks like from the outside.
 */
func NoteRestoreBoot(rc RestoreConfig) (undo bool, st *RestoreState, err error) {
	st, err = ReadRestoreState(rc)
	if err != nil || st == nil {
		return false, st, err
	}
	st.Boots++
	if err := writeState(rc, st); err != nil {
		return false, st, err
	}
	return st.Boots > 1, st, nil
}

func snapshot(src Sources, rc RestoreConfig) error {
	dir := rc.snapshotDir()
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, path := range parts(src) {
		if path == "" {
			continue
		}
		body, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			// Absent now, so absent in the snapshot: UndoRestore reads
			// that as "remove whatever the restore put there".
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func writeState(rc RestoreConfig, st *RestoreState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	/* Durable, for the same reason as the upgrade marker: this file is the
	 * only thing that makes an unconfirmed restore revert, and losing it to
	 * a power cut inside the window keeps a restore nobody confirmed. See
	 * internal/durable. */
	return durable.WriteFile(rc.markerPath(), append(b, '\n'), 0o600)
}

/* withLanIface rewrites the one key, leaving everything else byte for byte.
 *
 * Not a parse-and-regenerate: panel.conf is somebody's file, with their
 * comments and their ordering, and a restore that returned it reformatted
 * would be a restore that changed things nobody asked about. If the key is
 * absent it is appended with a note saying why, since a machine restored
 * from a backup that had no lan_iface still needs one.
 */
func withLanIface(conf, iface string) string {
	lines := strings.Split(conf, "\n")
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		if !ok || strings.TrimSpace(k) != "lan_iface" {
			continue
		}
		lines[i] = "lan_iface = " + iface
		return strings.Join(lines, "\n")
	}
	out := strings.TrimRight(conf, "\n")
	return out + "\n\n# Set during a restore: the interface in the backup " +
		"does not exist on this machine.\nlan_iface = " + iface + "\n"
}

/* withWanIface sets or removes the internet's port (1.203.0), leaving the
 * rest of the file as it was: WanAuto removes the key, a port sets it. */
func withWanIface(conf, iface string) string {
	lines := strings.Split(conf, "\n")
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		if !ok || strings.TrimSpace(k) != "wan_iface" {
			continue
		}
		if iface == WanAuto {
			return strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		}
		lines[i] = "wan_iface = " + iface
		return strings.Join(lines, "\n")
	}
	if iface == WanAuto {
		return conf
	}
	return strings.TrimRight(conf, "\n") + "\n\n# Set during a restore: the port in the backup " +
		"does not exist on this machine.\nwan_iface = " + iface + "\n"
}

/* The accounts snapshot lives beside the file snapshot.
 *
 * Accounts are restored by panel-api, which owns the database, while the
 * files are restored by the broker. That split is unavoidable -- but the
 * SNAPSHOT does not have to be split with it, and it should not be: two
 * snapshots in two tiers means two things to keep in step and a
 * half-undone restore when they disagree.
 *
 * So panel-api sends the accounts it is about to replace DOWN, they are
 * kept here with everything else, and an undo hands them back up. One
 * directory, one marker, one description of what "before" was.
 */
func SaveAccountsSnapshot(rc RestoreConfig, raw []byte) error {
	if len(raw) == 0 {
		return errors.New("no accounts were sent to keep a copy of")
	}
	return os.WriteFile(filepath.Join(rc.snapshotDir(), "accounts.json"), raw, 0o600)
}

/* LoadAccountsSnapshot returns the accounts as they were before the
 * restore, for an undo to put back.
 *
 * A missing file is an error rather than an empty set: "there were no
 * accounts" is not a thing that can be true of a working appliance, so an
 * absent snapshot means something went wrong and restoring nothing would
 * lock everybody out.
 */
/* MarkReverted records that the snapshot has been put back.
 *
 * Without it, "a snapshot is present" cannot be told apart from "there is
 * something to undo", and those are different things. After an undo the
 * snapshot is no longer what came BEFORE -- it is what the machine is
 * running now, so there is nothing left to go back to. `panelctl restore
 * status` said "`revert` would undo that one" about a machine that had just
 * reverted, which invites somebody to repeat a no-op and reads as though a
 * restore were still hanging around.
 *
 * Written INSIDE the snapshot directory on purpose: `snapshot()` does a
 * RemoveAll on that directory before every restore, so a new restore clears
 * this without anything having to remember to. One less pair of things to
 * keep in step.
 *
 * Only called when BOTH halves of the undo succeeded. A files-only undo
 * leaves real work outstanding and must not be recorded as finished.
 */
func MarkReverted(rc RestoreConfig) error {
	return os.WriteFile(filepath.Join(rc.snapshotDir(), "reverted"),
		[]byte(time.Now().Format(time.RFC3339)+"\n"), 0o600)
}

// RevertedAt reports when the snapshot was last put back, if it was.
func RevertedAt(rc RestoreConfig) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(rc.snapshotDir(), "reverted"))
	if err != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	if err != nil {
		/* Unparseable but present still means it happened; the time is the
		 * detail and the fact is the point. */
		return time.Time{}, true
	}
	return t, true
}

func LoadAccountsSnapshot(rc RestoreConfig) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(rc.snapshotDir(), "accounts.json"))
	if err != nil {
		return nil, fmt.Errorf("the accounts from before the restore could "+
			"not be read, so they cannot be put back: %w", err)
	}
	return b, nil
}
