package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

/* Paused devices (1.133.0; design/appliances.md, decisions 178-181).
 *
 * A device's internet paused, by its hardware address, until a time or
 * until it is resumed: from the Network page's device drawer by an
 * administrator, from the household page by anybody signed in to it, of
 * a device or of a person -- all their devices (1.135.0). The web tier
 * decides who may; the broker keeps the list and the router's
 * firewall drops what the device sends through it (nftconf.WithPaused,
 * in withLocal). Only on a router: a machine that routes nobody's
 * traffic has nothing to pause.
 *
 * Kept in the firewall's state directory, paused.json; one whose time has
 * come is taken off the list within half a minute, and the firewall
 * rendered again. */

const pausedFile = "paused.json"

// PauseMax is the longest a pause with an end may run; "until resumed" has none.
const PauseMax = 48 * time.Hour

var pauseMACRE = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

/* Everyone is the pause of every device at once (1.161.0, decision 271):
 * the household page's "Everyone", in the list by this name in place of
 * a hardware address, and dropped by one rule for all the LAN sends. */
const Everyone = "everyone"

// pauseTarget says a pause is of a device, or of everyone.
func pauseTarget(m string) bool { return m == Everyone || pauseMACRE.MatchString(m) }

// Pause is one paused device.
type Pause struct {
	MAC string `json:"mac"`
	// Until is when it ends by itself; nil, when it is resumed.
	Until *time.Time `json:"until,omitempty"`
	At    time.Time  `json:"at"`
	By    string     `json:"by"`
	/* Person is the person paused, when the pause is a person's rather
	 * than one device's (1.135.0, decision 185): every device given to
	 * them is paused under it, and resuming the person resumes them. */
	Person int64 `json:"person,omitempty"`
}

// PausesConfig is what the list needs.
type PausesConfig struct {
	Path string
	// Available says the machine routes devices' traffic: Router on, a LAN known.
	Available func() bool
	// Changed renders the firewall again (the gate's Changed).
	Changed func(ctx context.Context, what, by string)
	Now     func() time.Time
	Logger  *log.Logger
	Every   time.Duration
}

// Pauses is the list.
type Pauses struct {
	cfg PausesConfig
	mu  sync.Mutex
}

// NewPauses makes it; Run takes ended ones off.
func NewPauses(cfg PausesConfig) *Pauses {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Every == 0 {
		cfg.Every = 30 * time.Second
	}
	return &Pauses{cfg: cfg}
}

func (p *Pauses) load() map[string]Pause {
	out := map[string]Pause{}
	b, err := os.ReadFile(p.cfg.Path)
	if err != nil {
		return out
	}
	var list []Pause
	if json.Unmarshal(b, &list) == nil {
		for _, e := range list {
			if pauseTarget(e.MAC) {
				out[e.MAC] = e
			}
		}
	}
	return out
}

func (p *Pauses) save(m map[string]Pause) error {
	list := make([]Pause, 0, len(m))
	for _, e := range m {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].MAC < list[j].MAC })
	b, _ := json.MarshalIndent(list, "", "  ")
	return installFile(p.cfg.Path, b, 0o640)
}

// active is the pauses in force now.
func (p *Pauses) active(m map[string]Pause) []Pause {
	now := p.cfg.Now()
	var out []Pause
	for _, e := range m {
		if e.Until == nil || now.Before(*e.Until) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out
}

// List is the pauses in force.
func (p *Pauses) List() []Pause {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active(p.load())
}

// MACs is the paused devices' hardware addresses, for the firewall.
func (p *Pauses) MACs() []string {
	var out []string
	for _, e := range p.List() {
		out = append(out, e.MAC)
	}
	return out
}

// Set pauses a device until a time (zero: until it is resumed).
func (p *Pauses) Set(ctx context.Context, mac string, until time.Time, by string, person int64) (Pause, string) {
	mac = strings.ToLower(mac)
	if !pauseTarget(mac) {
		return Pause{}, "that is not a device's hardware address"
	}
	if p.cfg.Available != nil && !p.cfg.Available() {
		return Pause{}, "only a router can pause a device's internet: this machine routes nobody's traffic"
	}
	now := p.cfg.Now()
	if !until.IsZero() && (!until.After(now) || until.Sub(now) > PauseMax) {
		return Pause{}, "a pause ends between now and two days from now, or when it is resumed"
	}
	e := Pause{MAC: mac, At: now.UTC(), By: by, Person: person}
	if !until.IsZero() {
		u := until.UTC()
		e.Until = &u
	}
	p.mu.Lock()
	m := p.load()
	m[mac] = e
	err := p.save(m)
	p.mu.Unlock()
	if err != nil {
		return Pause{}, "the pause could not be recorded: " + err.Error()
	}
	if mac == "everyone" {
		p.changed(ctx, "the internet paused for everyone", by)
	} else {
		p.changed(ctx, "the internet paused for "+mac, by)
	}
	return e, ""
}

// Clear resumes a device; says whether it was paused.
func (p *Pauses) Clear(ctx context.Context, mac, by string) (bool, string) {
	mac = strings.ToLower(mac)
	if !pauseTarget(mac) {
		return false, "that is not a device's hardware address"
	}
	p.mu.Lock()
	m := p.load()
	_, was := m[mac]
	delete(m, mac)
	err := p.save(m)
	p.mu.Unlock()
	if err != nil {
		return was, "the pause could not be taken off: " + err.Error()
	}
	if was {
		if mac == "everyone" {
			p.changed(ctx, "the internet resumed for everyone", by)
		} else {
			p.changed(ctx, "the internet resumed for "+mac, by)
		}
	}
	return was, ""
}

func (p *Pauses) changed(ctx context.Context, what, by string) {
	if p.cfg.Changed != nil {
		p.cfg.Changed(ctx, what, by)
	}
}

// Prune takes ended pauses off the list; says how many.
func (p *Pauses) Prune(ctx context.Context) int {
	p.mu.Lock()
	m := p.load()
	keep := map[string]Pause{}
	for _, e := range p.active(m) {
		keep[e.MAC] = e
	}
	n := len(m) - len(keep)
	if n > 0 {
		if err := p.save(keep); err != nil {
			p.cfg.Logger.Printf("paused devices: could not take %d ended pause(s) off: %v", n, err)
		}
	}
	p.mu.Unlock()
	if n > 0 {
		p.changed(ctx, endedWords(m, keep), "")
	}
	return n
}

// Run prunes every Every until ctx ends.
func (p *Pauses) Run(ctx context.Context) {
	t := time.NewTicker(p.cfg.Every)
	defer t.Stop()
	for {
		p.Prune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

/* RegisterPauseVerbs adds core.pause.state, core.pause.set and
 * core.pause.clear: the web tier's alone (CoreOnly), which decides who may
 * pause which device. */
func RegisterPauseVerbs(reg *Registry, p *Pauses) {
	reg.Add(&Verb{
		Name: "core.pause.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "The devices whose internet is paused, and whether this machine can pause one.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			avail := p.cfg.Available == nil || p.cfg.Available()
			list := p.List()
			if list == nil {
				list = []Pause{}
			}
			return map[string]any{"available": avail, "paused": list}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.pause.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Pause a device's internet, until a time or until it is resumed.",
		Validate: func(args json.RawMessage) error {
			_, err := pauseArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := pauseArgs(args)
			if a.Until.IsZero() {
				return "paused " + a.MAC + " until resumed"
			}
			return "paused " + a.MAC + " until " + a.Until.UTC().Format(time.RFC3339)
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := pauseArgs(req.Args)
			if err != nil {
				return nil, err
			}
			e, problem := p.Set(ctx, a.MAC, a.Until, req.Actor.User, a.Person)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "pause": e}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.pause.clear", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Resume a paused device's internet.",
		Validate: func(args json.RawMessage) error {
			_, err := pauseArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := pauseArgs(args)
			return "resumed " + a.MAC
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := pauseArgs(req.Args)
			if err != nil {
				return nil, err
			}
			was, problem := p.Clear(ctx, a.MAC, req.Actor.User)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "was_paused": was}, nil
		},
	})
}

type pauseArg struct {
	MAC    string    `json:"mac"`
	Until  time.Time `json:"until"`
	Person int64     `json:"person"`
}

func pauseArgs(args json.RawMessage) (pauseArg, error) {
	var a struct {
		MAC    string `json:"mac"`
		Until  string `json:"until"`
		Person int64  `json:"person"`
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return pauseArg{}, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	if a.Person < 0 {
		return pauseArg{}, proto.Errorf(proto.CodeBadArgs, "person: not a person")
	}
	out := pauseArg{MAC: strings.ToLower(a.MAC), Person: a.Person}
	if !pauseTarget(out.MAC) {
		return out, proto.Errorf(proto.CodeBadArgs, "mac: not a hardware address")
	}
	if a.Until != "" {
		t, err := time.Parse(time.RFC3339, a.Until)
		if err != nil {
			return out, proto.Errorf(proto.CodeBadArgs, "until: not a time (RFC 3339)")
		}
		out.Until = t
	}
	return out, nil
}

/* endedWords says which pauses ended, for the Activity page: "a pause
 * ended for aa:bb:..", or how many. */
func endedWords(was, now map[string]Pause) string {
	var gone []string
	for mac := range was {
		if _, ok := now[mac]; !ok {
			gone = append(gone, mac)
		}
	}
	sort.Strings(gone)
	switch {
	case len(gone) == 1 && gone[0] == "everyone":
		return "the pause for everyone ended"
	case len(gone) == 1:
		return "the pause for " + gone[0] + " ended"
	default:
		return strconv.Itoa(len(gone)) + " pauses ended"
	}
}
