package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

/* The profiles page's one question (1.98.0; design/appliances.md, decisions
 * 6, 7 and 19): after the first sign-in of a fresh install, what is this
 * machine for -- Router, or decide later?
 *
 * Asked once. The answer is kept beside the modules' state file, in
 * profile.json, and is one of:
 *
 *   pending   a fresh install, not answered yet;
 *   done      answered: "decide later" was chosen, or Router was switched
 *             on (from the page or the Modules page), or the machine was
 *             already in use when 1.98.0 arrived.
 *
 * FRESH OR UPGRADED is told at the first start of 1.98.0, before anything
 * else writes the modules' state: a machine whose state file already
 * records a module was in use, and is not asked; one with none is new.
 * Machines older than the state file (before 1.92.0) are asked once too,
 * unless Router is on -- which the 1.96.0 upgrade makes it wherever
 * lan_iface is set, so a router never sees the page.
 */

// ProfileChoices are the modules the page offers: switching one on answers it.
var ProfileChoices = []string{"router", "nas", "apps"}

type profileFile struct {
	State  string    `json:"state"` // "pending" or "done"
	Choice string    `json:"choice,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

type profileState struct {
	mu   sync.Mutex
	path string
	f    profileFile
}

func (g *ModuleGate) profilePath() string {
	return filepath.Join(filepath.Dir(g.cfg.StatePath), "profile.json")
}

/* InitProfile is called at start, before SeedOnce: see above. routes says
 * panel.conf names a LAN port: a router, whatever its state file says, is
 * not new (review, 1.98.0) -- one from before 1.92 has no state file, and
 * would otherwise be sent to the page the day Router is switched off. */
func (g *ModuleGate) InitProfile(routes bool) {
	p := &profileState{path: g.profilePath()}
	b, err := os.ReadFile(p.path)
	switch {
	case err == nil:
		if json.Unmarshal(b, &p.f) != nil || (p.f.State != "pending" && p.f.State != "done") {
			/* Unreadable is not "new": asking an administrator of a machine
			 * in use what it is for is a nuisance; not asking a fresh one
			 * costs nothing, since the Modules page links to the page. */
			p.f = profileFile{State: "done", By: "unreadable profile.json"}
		}
	case errors.Is(err, os.ErrNotExist):
		g.mu.RLock()
		used := len(g.file.Modules) > 0
		g.mu.RUnlock()
		if routes {
			p.f = profileFile{State: "done", By: "already a router when 1.98.0 was installed", At: time.Now().UTC()}
		} else if used {
			p.f = profileFile{State: "done", By: "already in use when 1.98.0 was installed", At: time.Now().UTC()}
		} else {
			p.f = profileFile{State: "pending", At: time.Now().UTC()}
		}
		if err := p.save(); err != nil {
			g.cfg.Logger.Printf("WARNING: could not record whether this machine is new: %v", err)
		}
	default:
		g.cfg.Logger.Printf("WARNING: could not read %s: %v", p.path, err)
		p.f = profileFile{State: "done"}
	}
	g.profile = p
}

func (p *profileState) save() error {
	b, err := json.Marshal(p.f)
	if err != nil {
		return err
	}
	return installFile(p.path, b, 0o640)
}

/* ProfilePending says the page is to be shown: not answered, and nothing
 * it offers on. Router, NAS or Apps on counts as an answer whoever switched
 * it on (1.121.0: the operator's Protectli, made a NAS with Jellyfin from
 * the Modules page, was sent back to the page asking whether it was a
 * router at every visit to Home). */
func (g *ModuleGate) ProfilePending() bool {
	if g.profile == nil {
		return false
	}
	g.profile.mu.Lock()
	pending := g.profile.f.State == "pending"
	g.profile.mu.Unlock()
	if !pending {
		return false
	}
	for _, id := range ProfileChoices {
		if _, known := g.known[id]; known && g.Enabled(id) {
			return false
		}
	}
	return true
}

// answerProfile records the question as answered.
func (g *ModuleGate) answerProfile(choice, by string) error {
	if g.profile == nil {
		return fmt.Errorf("the profile question is not set up on this device")
	}
	g.profile.mu.Lock()
	defer g.profile.mu.Unlock()
	if g.profile.f.State == "done" {
		return nil
	}
	prev := g.profile.f
	g.profile.f = profileFile{State: "done", Choice: choice, By: by, At: time.Now().UTC()}
	if err := g.profile.save(); err != nil {
		g.profile.f = prev
		return err
	}
	return nil
}

// RegisterProfileVerbs installs core.profile.state and core.profile.answer.
func RegisterProfileVerbs(reg *Registry, g *ModuleGate) {
	reg.Add(&Verb{
		Name:     "core.profile.state",
		Module:   "core",
		CoreOnly: true,
		Summary:  "Whether the profiles page is still to be shown after the first sign-in.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"pending": g.ProfilePending()}, nil
		},
	})
	reg.Add(&Verb{
		Name:     "core.profile.answer",
		Module:   "core",
		CoreOnly: true,
		Mutates:  true,
		Summary:  "Answer the profiles page: decide later.",
		Validate: func(args json.RawMessage) error {
			var a struct {
				Choice string `json:"choice"`
			}
			if json.Unmarshal(args, &a) != nil || a.Choice != "later" {
				/* Router is chosen by switching it on, which answers this
				 * too; "later" is the only answer given here. */
				return proto.Errorf(proto.CodeBadArgs, `choice is "later"`)
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if err := g.answerProfile("later", req.Actor.User); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}
