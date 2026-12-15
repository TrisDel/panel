package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	"panel/internal/broker/proto"
)

/* Catching up after an update (1.118.0; the operator's decision).
 *
 * An update can give a module that is on packages it did not have: NAS's
 * Samba at 1.116.0, which nothing installed until somebody pressed "Install
 * what it needs" on the Modules page (1.116.1). Now the broker installs them
 * itself, once for each version it runs as:
 *
 *   - not while an update is waiting to be confirmed: a rollback must not
 *     meet apt half-way, and a version that is rolled back gets no packages
 *     it would not keep;
 *   - not while another job runs: one at a time, as always;
 *   - each module in turn, through the same job as the button, so the
 *     Modules page shows its steps, and a failure stays there with the
 *     button to try again;
 *   - and then never again for this version, failed or not: a machine with
 *     no internet should not run apt at every start.
 */

// CatchUpConfig says when and as what the catch-up runs.
type CatchUpConfig struct {
	Version string
	// Pending says an update is waiting to be confirmed.
	Pending func() bool
	// First is the wait before the first look; Every between looks.
	First, Every time.Duration
}

func (in *Installer) caughtUpPath() string { return filepath.Join(in.cfg.StateDir, "caught-up.json") }

func (in *Installer) caughtUp() string {
	var m struct {
		Version string `json:"version"`
	}
	if b, err := os.ReadFile(in.caughtUpPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m.Version
}

/* behind are the modules that are on and lack packages, in a fixed order.
 * Base modules have nothing to install; one turned off in panel.conf is
 * not the update's to change. */
func (in *Installer) behind() []string {
	in.gate.mu.RLock()
	known := make(map[string]ModuleInfo, len(in.gate.known))
	for id, info := range in.gate.known {
		known[id] = info
	}
	in.gate.mu.RUnlock()
	var out []string
	for id, info := range known {
		if info.Base || info.ForcedOff || !in.gate.Enabled(id) {
			continue
		}
		if len(in.gate.Missing(id)) > 0 {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (in *Installer) running() bool {
	j := in.Current()
	return j != nil && j.State == "running"
}

/* CatchUp runs until this version has been caught up with, or ctx ends.
 * It returns the modules it started a job for. */
func (in *Installer) CatchUp(ctx context.Context, cc CatchUpConfig) []string {
	if cc.Version == "" || cc.Version == "dev" {
		return nil
	}
	if cc.Every <= 0 {
		cc.Every = 30 * time.Second
	}
	if in.caughtUp() == cc.Version {
		return nil
	}
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	if !wait(cc.First) {
		return nil
	}
	// Until nothing stands in the way.
	for (cc.Pending != nil && cc.Pending()) || in.running() {
		if !wait(cc.Every) {
			return nil
		}
	}
	var started []string
	by := proto.Actor{User: "the " + cc.Version + " update"}
	for _, id := range in.behind() {
		// Installing one module can install another's (what it requires).
		if len(in.gate.Missing(id)) == 0 {
			continue
		}
		in.cfg.Logger.Printf("modules: %s is on and lacks %v since the update; installing them", id, in.gate.Missing(id))
		if _, problem := in.Install(id, "internet", by); problem != "" {
			in.cfg.Logger.Printf("modules: could not start installing %s after the update: %s", id, problem)
			continue
		}
		started = append(started, id)
		for in.running() {
			if !wait(time.Second) {
				return started
			}
		}
	}
	b, _ := json.Marshal(map[string]string{"version": cc.Version})
	if err := os.WriteFile(in.caughtUpPath(), b, 0o640); err != nil {
		in.cfg.Logger.Printf("modules: could not record catching up with %s: %v", cc.Version, err)
	}
	return started
}
