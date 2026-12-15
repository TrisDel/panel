package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/mikrotik"
	"panel/internal/netzones"
	"panel/internal/secret"
)

/* Wi-Fi for guests, and devices put on Isolated or Guest by the access
 * points (1.223.0; mikrotik/networks.go). The operator, 2 December 2026,
 * after his wAP ax was on the router's second LAN port: "isolation and
 * guest should work good right? How can we check?" -- they did not; the
 * AP gave everything to Home. Agreed from the mockup: one Wi-Fi name for
 * guests on every access point, both bands, with a password and a code to
 * join; things and visitors' devices moved by their hardware address
 * under the family's Wi-Fi name, so nothing has to be joined again.
 *
 * What is wanted is kept here, in aps.json: the guest network, and the
 * devices moved (panel-api sends the whole list whenever a device is
 * sorted: ap.moves.set). Every AP is made to match it (syncAll); a
 * network switched off on the router takes its part off the APs.
 *
 * Wi-Fi for guests changes as an AP's network does: made at once, undone
 * unless kept (ap.wifi.confirm). Moving a device is not held: it is one
 * device, and the page undoes it by sorting it back.
 *
 * Each AP gets an undo of its own while its VLANs are switched on, in
 * case the panel cannot reach it afterwards (mikrotik.Arm); the panel
 * removes it once it has read the AP back. */

// apGuest is Wi-Fi for guests as kept.
type apGuest struct {
	On         bool   `json:"on"`
	SSID       string `json:"ssid"`
	Passphrase string `json:"passphrase"`
}

// apSynced is what one AP's sync came to.
type apSynced struct {
	AP      string   `json:"ap"`
	Name    string   `json:"name"`
	Changed []string `json:"changed,omitempty"`
	Problem string   `json:"problem,omitempty"`
}

// apSafety is how long an AP waits for the panel before undoing its VLANs itself.
const apSafety = 4 * time.Minute

/* wantLocked is what every AP is to carry: the router's networks that
 * are on, Wi-Fi for guests if Guest is, the devices moved to a network that is. */
func (s *apStore) wantLocked() mikrotik.Networks {
	on := map[string]int{}
	if s.cfg.Networks != nil {
		on = s.cfg.Networks()
	}
	n := mikrotik.Networks{Moves: map[string]int{}}
	for _, v := range on {
		n.Tags = append(n.Tags, v)
	}
	sort.Ints(n.Tags)
	if g := s.file.Guest; g != nil && g.On {
		if v, ok := on[netzones.Guest]; ok {
			n.Guest = &mikrotik.Guest{SSID: g.SSID, Passphrase: g.Passphrase, VLAN: v}
		}
	}
	for mac, net := range s.file.Moves {
		if v, ok := on[net]; ok {
			n.Moves[mac] = v
		}
	}
	return n
}

/* syncAll makes every AP match what is wanted, each in turn, and reads
 * each back that switched its VLANs on, removing its undo once it
 * answers. Held under s.changing by the caller. */
func (s *apStore) syncAll(ctx context.Context, safety time.Duration) []apSynced {
	s.mu.Lock()
	want := s.wantLocked()
	recs := append([]apRecord(nil), s.file.APs...)
	if len(want.Tags) > 0 && (want.Guest != nil || len(want.Moves) > 0) {
		s.file.Carried = true
		if err := s.saveLocked(); err != nil {
			s.logf("could not write down that the access points carry networks: %v", err)
		}
	}
	s.mu.Unlock()
	out := make([]apSynced, 0, len(recs))
	for _, r := range recs {
		res := apSynced{AP: r.ID, Name: r.Account.Identity}
		st, err := s.read(ctx, r, true)
		switch {
		case err != nil:
			res.Problem = problemWords(err)
		case st.ReadOnly || st.Package == "":
			res.Problem = "It runs RouterOS's older wireless package, which the panel does not change."
		default:
			if st.Identity != "" {
				res.Name = st.Identity
			}
			res.Changed, res.Problem = s.syncOne(ctx, r, st.Package, want, safety)
			if res.Problem == "" {
				q, p := s.syncQoS(ctx, r, st.Package)
				res.Changed, res.Problem = append(res.Changed, q...), p
			}
		}
		if res.Problem != "" {
			s.logf("%s (%s): %s", res.Name, r.Addr, res.Problem)
		}
		s.forgetReading(r.ID)
		out = append(out, res)
	}
	return out
}

func (s *apStore) syncOne(ctx context.Context, r apRecord, pkg string, want mikrotik.Networks, safety time.Duration) ([]string, string) {
	c := s.client(r)
	defer c.Close()
	sctx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout*4)
	defer cancel()
	got, err := c.SyncNetworks(sctx, pkg, want, safety)
	if err != nil && !got.Armed {
		var e *mikrotik.Error
		if errors.As(err, &e) {
			return got.Changed, "It refused: " + strings.TrimSpace(e.Detail+" "+e.Message)
		}
		if strings.HasPrefix(err.Error(), "the ") {
			return got.Changed, sentence(err.Error())
		}
		return got.Changed, problemWords(err)
	}
	if !got.Armed {
		return got.Changed, ""
	}
	/* Its VLANs were switched on: read it back over a fresh connection,
	 * a few times while its bridge restarts, then take its undo off. */
	for try := 0; try < s.cfg.BackTries; try++ {
		if try > 0 {
			time.Sleep(s.cfg.BackWait)
		}
		c.Close()
		bctx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
		_, rerr := c.One(bctx, "/system/identity")
		if rerr == nil {
			derr := c.Disarm(bctx)
			cancel()
			if derr != nil {
				return got.Changed, "It is back, and its undo could not be taken off: it switches its VLANs off again in a few minutes."
			}
			return got.Changed, ""
		}
		cancel()
	}
	return got.Changed, fmt.Sprintf("The panel cannot reach it since its VLANs were switched on. It switches them off again by itself within %d minutes.",
		int(safety.Minutes()+0.5))
}

/* syncQoS makes the AP's Wi-Fi queues follow the panel's marks while it
 * marks, and puts back what the panel set when it stops (1.227.0). */
func (s *apStore) syncQoS(ctx context.Context, r apRecord, pkg string) ([]string, string) {
	marking := s.cfg.Marking != nil && s.cfg.Marking()
	s.mu.Lock()
	mine := append([]string(nil), s.file.QoSSet[r.ID]...)
	s.mu.Unlock()
	if !marking && len(mine) == 0 {
		return nil, ""
	}
	c := s.client(r)
	defer c.Close()
	qctx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout*2)
	defer cancel()
	changed, err := c.SyncQoS(qctx, pkg, marking, mine)
	s.mu.Lock()
	if s.file.QoSSet == nil {
		s.file.QoSSet = map[string][]string{}
	}
	set := map[string]bool{}
	for _, n := range mine {
		set[n] = true
	}
	for _, n := range changed {
		set[n] = marking
	}
	var now []string
	for n, on := range set {
		if on {
			now = append(now, n)
		}
	}
	sort.Strings(now)
	if len(now) == 0 {
		delete(s.file.QoSSet, r.ID)
	} else {
		s.file.QoSSet[r.ID] = now
	}
	if len(changed) > 0 {
		if serr := s.saveLocked(); serr != nil {
			s.logf("could not write down the Wi-Fi queues set: %v", serr)
		}
	}
	s.mu.Unlock()
	var words []string
	for _, n := range changed {
		words = append(words, map[bool]string{true: "Wi-Fi queues by the panel's marks on ", false: "Wi-Fi queues back to the access point's own on "}[marking]+n)
	}
	if err != nil {
		return words, "Its Wi-Fi queues could not be set: " + problemWords(err)
	}
	return words, ""
}

// sentence is an error's words as a sentence.
func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// problems is the APs' problems in one line, "" for none.
func problems(res []apSynced) string {
	var out []string
	for _, r := range res {
		if r.Problem != "" {
			out = append(out, r.Name+": "+r.Problem)
		}
	}
	return strings.Join(out, " ")
}

/* resync makes the APs match again, if the panel has ever had them carry
 * anything: an AP reset, a new one, a network switched on or off. Not
 * while a change waits. */
func (s *apStore) resync(why string) {
	s.mu.Lock()
	carried := s.file.Carried || len(s.file.QoSSet) > 0
	s.mu.Unlock()
	if !carried && (s.cfg.Marking == nil || !s.cfg.Marking()) {
		return
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	s.mu.Lock()
	busy := s.pending != nil
	s.mu.Unlock()
	if busy {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, r := range s.syncAll(ctx, apSafety) {
		if len(r.Changed) > 0 {
			s.logf("%s, %s: %s", why, r.Name, strings.Join(r.Changed, ", "))
		}
	}
}

// guestOf is the guest network as kept, never nil.
func (s *apStore) guestLocked() apGuest {
	if s.file.Guest == nil {
		return apGuest{}
	}
	return *s.file.Guest
}

// netsOn is whether the router's Isolated and Guest networks are on.
func (s *apStore) netsOn() map[string]bool {
	out := map[string]bool{netzones.Isolated: false, netzones.Guest: false}
	if s.cfg.Networks != nil {
		for id := range s.cfg.Networks() {
			out[id] = true
		}
	}
	return out
}

// vlans is the router's networks that are on and their VLANs: which network a device the AP tagged is on.
func (s *apStore) vlans() map[string]int {
	if s.cfg.Networks == nil {
		return map[string]int{}
	}
	return s.cfg.Networks()
}

/* undoGuest puts Wi-Fi for guests back as it was before the change, on
 * every AP. */
func (s *apStore) undoGuest(p *apPending, reason string) error {
	s.changing.Lock()
	defer s.changing.Unlock()
	s.mu.Lock()
	before := p.GuestBefore
	s.file.Guest = before
	err := s.saveLocked()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res := s.syncAll(ctx, apSafety)
	if msg := problems(res); msg != "" && err == nil {
		err = errors.New(msg)
	}
	rec := AuditRecord{Module: "ap", Verb: "ap.wifi.rollback", Actor: p.Actor, Result: "ok", Detail: reason + ": Wi-Fi for guests"}
	if err != nil {
		rec.Result, rec.Detail = "error", rec.Detail+": "+err.Error()
		s.logf("the change to Wi-Fi for guests could not be undone everywhere: %v", err)
	} else {
		s.logf("the change to Wi-Fi for guests was undone: %s", reason)
	}
	if s.cfg.Auditor != nil {
		s.cfg.Auditor.Write(rec)
	}
	settled.add(Settlement{Subject: "ap", Scope: "guest", Outcome: "undone", Reason: reason, Actor: p.Actor, Note: p.Note, Failed: err != nil})
	return err
}

// apGuestChange is what ap.guest.commit is asked for.
type apGuestChange struct {
	On         bool   `json:"on"`
	SSID       string `json:"ssid"`
	Passphrase string `json:"passphrase"`
	WindowSec  int    `json:"window_sec,omitempty"`
}

func (a apGuestChange) check() error {
	if a.WindowSec != 0 {
		w := time.Duration(a.WindowSec) * time.Second
		if w < MinConfirmWindow || w > MaxConfirmWindow {
			return fmt.Errorf("the window must be between %s and %s", MinConfirmWindow, MaxConfirmWindow)
		}
	}
	if !a.On && a.SSID == "" {
		return nil
	}
	if err := (mikrotik.Setting{Key: mikrotik.KeySSID, Value: a.SSID}).Check(); err != nil {
		return err
	}
	return (mikrotik.Setting{Key: mikrotik.KeyPassphrase, Value: a.Passphrase}).Check()
}

// apMovesArgs is ap.moves.set's: every device moved, by hardware address, and its network.
type apMovesArgs struct {
	Moves map[string]string `json:"moves"`
}

func (a apMovesArgs) check() error {
	if len(a.Moves) > 1000 {
		return errors.New("at most 1000 devices")
	}
	for mac, net := range a.Moves {
		if !macOK(mac) {
			return fmt.Errorf("%q is not a hardware address", mac)
		}
		if net != netzones.Isolated && net != netzones.Guest {
			return fmt.Errorf("%q: isolated or guest", net)
		}
	}
	return nil
}

// registerNetworks adds ap.guest, ap.guest.commit and ap.moves.set.
func (s *apStore) registerNetworks(reg *Registry, needs []UnveilPath) {
	reg.Add(&Verb{
		Name: "ap.guest", Module: "ap", AlsoFor: []string{"core"},
		Summary:    "Wi-Fi for guests as the access points give it: on or off, its name and password; and whether the router's Isolated and Guest networks are on.",
		HighVolume: true,
		Needs:      needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			s.mu.Lock()
			g := s.guestLocked()
			n := len(s.file.APs)
			moves := map[string]int{}
			for _, net := range s.file.Moves {
				moves[net]++
			}
			s.mu.Unlock()
			return map[string]any{"guest": g, "networks": s.netsOn(), "aps": n, "moves": moves}, nil
		},
	})

	reg.Add(&Verb{
		Name: "ap.guest.commit", Module: "ap",
		Summary: "Change Wi-Fi for guests on every access point -- on or off, its name, its password -- to be kept or undone.",
		Mutates: true, Sensitive: true,
		Needs: needs,
		Validate: func(args json.RawMessage) error {
			var a apGuestChange
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "expected {\"on\", \"ssid\", \"passphrase\"}")
			}
			if err := a.check(); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a apGuestChange
			json.Unmarshal(args, &a)
			if !a.On {
				return "Wi-Fi for guests: off"
			}
			return "Wi-Fi for guests: on, as " + a.SSID
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a apGuestChange
			json.Unmarshal(req.Args, &a)
			s.changing.Lock()
			defer s.changing.Unlock()
			s.mu.Lock()
			busy := s.pending != nil
			n := len(s.file.APs)
			before := s.file.Guest
			s.mu.Unlock()
			switch {
			case busy:
				return nil, proto.Errorf(proto.CodeFailed, "a change to an access point's Wi-Fi is waiting to be kept or undone")
			case n == 0:
				return map[string]any{"ok": false, "problem": "There is no access point to give it."}, nil
			case a.On && !s.netsOn()[netzones.Guest]:
				return map[string]any{"ok": false, "problem": "The router's Guest network is off. Switch it on first, under Network › The line."}, nil
			}
			now := apGuest{On: a.On, SSID: a.SSID, Passphrase: a.Passphrase}
			if !a.On && before != nil {
				// Off keeps the name and password, for when it is on again.
				now.SSID, now.Passphrase = before.SSID, before.Passphrase
			}
			if before != nil && *before == now {
				return map[string]any{"ok": false, "problem": "That is how it is already."}, nil
			}
			var what []string
			switch {
			case before == nil || before.On != now.On:
				what = append(what, map[bool]string{true: "switched on", false: "switched off"}[now.On])
			default:
				if before.SSID != now.SSID {
					what = append(what, "name")
				}
				if before.Passphrase != now.Passphrase {
					what = append(what, "password")
				}
			}
			s.mu.Lock()
			s.file.Guest = &now
			err := s.saveLocked()
			s.mu.Unlock()
			if err != nil {
				return nil, err
			}
			window := 180 * time.Second
			if a.WindowSec != 0 {
				window = time.Duration(a.WindowSec) * time.Second
			}
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res := s.syncAll(sctx, window+apSafety)
			made := false
			for _, r := range res {
				made = made || r.Problem == ""
			}
			if !made {
				// No AP took it: put it back as it was, and say why.
				s.mu.Lock()
				s.file.Guest = before
				s.saveLocked()
				s.mu.Unlock()
				s.syncAll(sctx, apSafety)
				return map[string]any{"ok": false, "problem": problems(res), "aps": res}, nil
			}
			tok, err := secret.Token(16)
			if err != nil {
				return nil, err
			}
			at := time.Now()
			s.mu.Lock()
			s.pending = &apPending{Token: tok, Kind: "guest", GuestBefore: before, RadioName: "Wi-Fi for guests",
				What: what, Deadline: at.Add(window), CommittedAt: at, Actor: req.Actor.User,
				Note: "Wi-Fi for guests: " + strings.Join(what, ", ")}
			s.persistPendingLocked()
			s.armLocked()
			info := s.infoLocked()
			s.mu.Unlock()
			return map[string]any{"ok": true, "pending": info, "what": what, "aps": res, "problem": problems(res)}, nil
		},
	})

	reg.Add(&Verb{
		Name: "ap.moves.set", Module: "ap", AlsoFor: []string{"core"},
		Summary: "Which devices the access points put on the Isolated and Guest networks, by hardware address: the whole list.",
		Mutates: true,
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			var a apMovesArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "expected {\"moves\": {\"aa:bb:..\": \"isolated\"|\"guest\"}}")
			}
			if err := a.check(); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a apMovesArgs
			json.Unmarshal(args, &a)
			return fmt.Sprintf("%d devices on Isolated or Guest", len(a.Moves))
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a apMovesArgs
			json.Unmarshal(req.Args, &a)
			moves := map[string]string{}
			for mac, net := range a.Moves {
				moves[strings.ToLower(mac)] = net
			}
			s.changing.Lock()
			defer s.changing.Unlock()
			s.mu.Lock()
			same := len(moves) == len(s.file.Moves)
			for m, n := range moves {
				same = same && s.file.Moves[m] == n
			}
			s.file.Moves = moves
			err := s.saveLocked()
			busy, n := s.pending != nil, len(s.file.APs)
			s.mu.Unlock()
			if err != nil {
				return nil, err
			}
			switch {
			case n == 0 || same:
				return map[string]any{"ok": true}, nil
			case busy:
				// Made when the change waiting is kept or undone.
				return map[string]any{"ok": true, "waiting": true}, nil
			}
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res := s.syncAll(sctx, apSafety)
			return map[string]any{"ok": true, "aps": res, "problem": problems(res)}, nil
		},
	})
}
