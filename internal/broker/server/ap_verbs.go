package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"panel/internal/broker/proto"
	"panel/internal/mikrotik"
	"panel/internal/secret"
)

/* The access points (1.194.0; design/appliances.md, decisions 384-387):
 * MikroTik APs the panel reads and whose Wi-Fi it changes, over RouterOS's
 * REST API (internal/mikrotik).
 *
 * Here, in the broker, because of what is kept: each AP's login for the
 * panel's own account there, in a file only root reads -- the module's
 * daemon never sees one -- and every change in the audit trail. The
 * broker reaches the APs over the network itself; nothing it runs for
 * them is a program, and its sandbox needs no more than this directory.
 *
 * # A CHANGE WAITS TO BE KEPT
 *
 * Changing a network's name or password drops everyone on it, the person
 * making the change too, when that is how they are connected; a channel
 * the AP will not start on takes the network away. So a change is made at
 * once and undone by itself unless it is kept in time, as the panel's own
 * Wi-Fi's is (decision 218): the band at the top of every page counts it
 * down. One change at a time, across all the APs. The settings that undo
 * it are read from the AP before it is made, and kept on disk with its
 * deadline, so a broker that restarts mid-window still undoes it.
 *
 * Kept or undone, it goes to the settled feed as subject "ap", which
 * Home's Activity card names "Access point Wi-Fi". */

const apFileVersion = 1

// maxAPs: a home has a handful; this keeps a slip of a script from filling the file.
const maxAPs = 16

// APConfig configures the access points' verbs.
type APConfig struct {
	StateDir string
	Logger   *log.Logger
	Auditor  *Auditor
	// AnyAddress lets a test's AP be at 127.0.0.1, which ParseAddr refuses.
	AnyAddress bool
	// HTTPPort is plain HTTP's, tried at set-up when HTTPS does not answer: 80, or a test's.
	HTTPPort uint16
	// ReadTimeout bounds reading one AP; SetupTimeout setting one up (its certificate is signed there).
	ReadTimeout  time.Duration
	SetupTimeout time.Duration
	// Fresh is how long a reading is served again (the page asks every ten seconds, Home every thirty).
	Fresh time.Duration
	// UndoRetry is the wait between tries of an undo the AP did not answer.
	UndoRetry time.Duration
	/* MainWiFi is the panel's own Wi-Fi, when it has one on (1.218.0):
	 * what a new access point copies -- its name, password and country
	 * (a two-letter code). */
	MainWiFi func() (ssid, pass, country string, ok bool)
	/* Reserve keeps an address for a hardware address on the panel's DHCP
	 * (1.218.0), so a new access point stays where the panel looks. */
	Reserve func(mac, addr string) error
	/* Networks is the router's Isolated and Guest networks that are on,
	 * by id, and the VLAN each is (1.223.0; ap_networks.go). */
	Networks func() map[string]int
	/* Marking says the panel puts its priority marks on downloads (sharing
	 * the line on): the access points' Wi-Fi queues then follow them
	 * (1.227.0; mikrotik.SyncQoS). */
	Marking func() bool
	/* BackTries and BackWait are how often, and how far apart, an AP is
	 * read back after its VLANs were switched on; ResyncEvery how often
	 * the APs are made to match again (1.223.0). */
	BackTries   int
	BackWait    time.Duration
	ResyncEvery time.Duration
}

// apRecord is one AP as the file keeps it.
type apRecord struct {
	ID      string           `json:"id"`
	Addr    string           `json:"addr"`
	Account mikrotik.Account `json:"account"`
	Added   time.Time        `json:"added"`
	By      string           `json:"by,omitempty"`
}

type apFile struct {
	Version int        `json:"version"`
	APs     []apRecord `json:"aps"`
	/* Dismissed are the new MikroTiks "Not now" was said to (1.218.0),
	 * by hardware address: not offered again until gone from the leases
	 * and back. */
	Dismissed []string `json:"dismissed,omitempty"`
	/* Guest is Wi-Fi for guests; Moves the devices the APs put on
	 * Isolated or Guest, by hardware address; Carried, that the APs were
	 * ever given either (1.223.0; ap_networks.go). */
	Guest   *apGuest          `json:"guest,omitempty"`
	Moves   map[string]string `json:"moves,omitempty"`
	Carried bool              `json:"carried,omitempty"`
	// QoSSet is, by AP, the networks whose Wi-Fi queues the panel set to follow its marks (1.227.0).
	QoSSet map[string][]string `json:"qos_set,omitempty"`
}

// apPending is a change waiting to be kept.
type apPending struct {
	Token       string             `json:"token"`
	AP          string             `json:"ap"`
	Radio       string             `json:"radio"`
	RadioName   string             `json:"radio_name"`
	Package     string             `json:"package"`
	Undo        []mikrotik.Setting `json:"undo"`
	What        []string           `json:"what"`
	Deadline    time.Time          `json:"deadline"`
	CommittedAt time.Time          `json:"committed_at"`
	Actor       string             `json:"actor"`
	Note        string             `json:"note,omitempty"`
	// Kind is "guest" for Wi-Fi for guests, on every AP (1.223.0), with what it was before.
	Kind        string   `json:"kind,omitempty"`
	GuestBefore *apGuest `json:"guest_before,omitempty"`
}

type apReading struct {
	at    time.Time
	st    *mikrotik.State
	err   error
	ready chan struct{}
}

type apStore struct {
	cfg APConfig

	mu       sync.Mutex
	file     apFile
	pending  *apPending
	timer    *time.Timer
	readings map[string]*apReading
	// changing is held for a whole change or undo, so two do not cross on one AP.
	changing sync.Mutex
}

func (s *apStore) path() string        { return filepath.Join(s.cfg.StateDir, "aps.json") }
func (s *apStore) pendingPath() string { return filepath.Join(s.cfg.StateDir, "pending.json") }

func (s *apStore) logf(format string, a ...any) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Printf("ap: "+format, a...)
	}
}

// writeJSON0600 replaces a file of the store's: its neighbour written, then renamed.
func writeJSON0600(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (s *apStore) saveLocked() error { return writeJSON0600(s.path(), s.file) }

// find is an AP by its id; the caller holds mu.
func (s *apStore) find(id string) (apRecord, bool) {
	for _, r := range s.file.APs {
		if r.ID == id {
			return r, true
		}
	}
	return apRecord{}, false
}

// lookup is find, under the lock.
func (s *apStore) lookup(id string) (apRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.find(id)
}

func (s *apStore) client(r apRecord) *mikrotik.Client {
	return mikrotik.NewClient(r.Account.Base, r.Account.User, r.Account.Pass, r.Account.Pin)
}

/* read is an AP's reading: the last, while it is fresh; otherwise one
 * made now, shared by everyone asking meanwhile. */
func (s *apStore) read(ctx context.Context, r apRecord, fresh bool) (*mikrotik.State, error) {
	s.mu.Lock()
	if g := s.readings[r.ID]; g != nil {
		select {
		case <-g.ready:
			if !fresh && time.Since(g.at) < s.cfg.Fresh {
				s.mu.Unlock()
				return g.st, g.err
			}
		default: // being read: wait for it
			s.mu.Unlock()
			select {
			case <-g.ready:
				return g.st, g.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	g := &apReading{ready: make(chan struct{})}
	s.readings[r.ID] = g
	s.mu.Unlock()

	rctx, cancel := context.WithTimeout(context.Background(), s.cfg.ReadTimeout)
	c := s.client(r)
	st, err := c.Read(rctx)
	c.Close()
	cancel()
	s.mu.Lock()
	g.st, g.err, g.at = st, err, time.Now()
	close(g.ready)
	s.mu.Unlock()
	return st, err
}

func (s *apStore) forgetReading(id string) {
	s.mu.Lock()
	delete(s.readings, id)
	s.mu.Unlock()
}

/* problemWords is why an AP cannot be read, as its page says it. */
func problemWords(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, mikrotik.ErrPin):
		return "It answers with another certificate than the one the panel knows: it was reset, or something else " +
			"answers at its address. Set it up again with its admin login if it was reset."
	case mikrotik.IsStatus(err, http.StatusUnauthorized):
		return "It no longer lets the panel's account in: it was reset, or the account was changed there. Set it up again with its admin login."
	case mikrotik.IsStatus(err, http.StatusForbidden):
		return "It lets the panel's account in, but not to read its Wi-Fi: set it up again with its admin login."
	case errors.Is(err, context.DeadlineExceeded):
		return "It is not answering."
	}
	var e *mikrotik.Error
	if errors.As(err, &e) {
		return "It answered with an error: " + e.Error()
	}
	return "It is not answering (" + err.Error() + ")."
}

// apChannel is a channel the page offers.
type apChannel struct {
	MHz     int  `json:"mhz"`
	Channel int  `json:"channel"`
	Radar   bool `json:"radar,omitempty"`
}

func apChannels() map[string][]apChannel {
	out := map[string][]apChannel{}
	for _, b := range []string{"2.4", "5"} {
		for _, f := range mikrotik.Channels(b) {
			out[b] = append(out[b], apChannel{MHz: f, Channel: mikrotik.Channel(f), Radar: mikrotik.Radar(f)})
		}
	}
	return out
}

// apView is an AP as ap.list answers it: what it is now, never the panel's login there.
type apView struct {
	ID       string             `json:"id"`
	Addr     string             `json:"addr"`
	Name     string             `json:"name"`
	Board    string             `json:"board,omitempty"`
	Version  string             `json:"version,omitempty"`
	Uptime   int64              `json:"uptime_sec,omitempty"`
	Online   bool               `json:"online"`
	Problem  string             `json:"problem,omitempty"`
	Package  string             `json:"package,omitempty"`
	ReadOnly bool               `json:"read_only,omitempty"`
	Radios   []mikrotik.Radio   `json:"radios"`
	Stations []mikrotik.Station `json:"stations"`
	From     string             `json:"from,omitempty"`
	Added    time.Time          `json:"added"`
}

func viewOf(r apRecord, st *mikrotik.State, err error) apView {
	v := apView{ID: r.ID, Addr: r.Addr, Name: r.Account.Identity, Board: r.Account.Board, Version: r.Account.Version,
		From: r.Account.From, Added: r.Added, Radios: []mikrotik.Radio{}, Stations: []mikrotik.Station{}}
	if err != nil || st == nil {
		v.Problem = problemWords(err)
		return v
	}
	v.Online = true
	if st.Identity != "" {
		v.Name = st.Identity
	}
	v.Board, v.Version, v.Uptime = st.Board, st.Version, st.Uptime
	v.Package, v.ReadOnly, v.Radios, v.Stations = st.Package, st.ReadOnly, st.Radios, st.Stations
	if st.Package == "" {
		v.Problem = "It has no Wi-Fi package installed."
	}
	return v
}

// list reads every AP at once.
func (s *apStore) list(ctx context.Context, fresh bool) []apView {
	s.mu.Lock()
	recs := append([]apRecord(nil), s.file.APs...)
	s.mu.Unlock()
	out := make([]apView, len(recs))
	var wg sync.WaitGroup
	for i, r := range recs {
		wg.Add(1)
		go func(i int, r apRecord) {
			defer wg.Done()
			st, err := s.read(ctx, r, fresh)
			out[i] = viewOf(r, st, err)
		}(i, r)
	}
	wg.Wait()
	return out
}

func (s *apStore) info() *PendingInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.infoLocked()
}

func (s *apStore) infoLocked() *PendingInfo {
	p := s.pending
	if p == nil {
		return nil
	}
	return &PendingInfo{Token: p.Token, Deadline: p.Deadline, Remaining: int(time.Until(p.Deadline).Seconds()),
		Actor: p.Actor, Scope: p.AP + " " + p.RadioName}
}

// apChange is what ap.wifi.commit is asked for: each field left out stays.
type apChange struct {
	AP         string  `json:"ap"`
	Radio      string  `json:"radio"`
	SSID       *string `json:"ssid,omitempty"`
	Passphrase *string `json:"passphrase,omitempty"`
	// Channel in MHz: 0 is the AP's own choice.
	Channel *int  `json:"channel,omitempty"`
	On      *bool `json:"on,omitempty"`
	// Width is the widest the channel may be (mikrotik.Widths); "" for the AP's own choice (1.218.0).
	Width     *string `json:"width,omitempty"`
	WindowSec int     `json:"window_sec,omitempty"`
}

var apIDOK = func(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// radioIDOK is RouterOS's ".id": "*" and hex digits.
func radioIDOK(s string) bool {
	if len(s) < 2 || len(s) > 12 || s[0] != '*' {
		return false
	}
	for _, r := range s[1:] {
		if !unicode.Is(unicode.ASCII_Hex_Digit, r) {
			return false
		}
	}
	return true
}

// settings is the change as RouterOS settings, those that differ from r.
func (a apChange) settings(r mikrotik.Radio) ([]mikrotik.Setting, []string, error) {
	var set []mikrotik.Setting
	var what []string
	if a.SSID != nil && *a.SSID != r.SSID {
		set, what = append(set, mikrotik.Setting{Key: mikrotik.KeySSID, Value: *a.SSID}), append(what, "name")
	}
	if a.Passphrase != nil && *a.Passphrase != r.Passphrase {
		set, what = append(set, mikrotik.Setting{Key: mikrotik.KeyPassphrase, Value: *a.Passphrase}), append(what, "password")
	}
	if a.Channel != nil {
		if r.Master != "" {
			return nil, nil, errors.New("this network shares " + r.Master + "'s channel: change it there")
		}
		cur := r.Frequency
		switch {
		case *a.Channel == 0 && cur != "":
			set, what = append(set, mikrotik.Setting{Key: mikrotik.KeyFrequency, Unset: true}), append(what, "channel")
		case *a.Channel != 0 && fmt.Sprint(*a.Channel) != cur:
			if b := mikrotik.BandOf(*a.Channel); r.Band != "" && b != r.Band {
				return nil, nil, fmt.Errorf("this radio is %s GHz; that channel is %s GHz", r.Band, b)
			}
			set, what = append(set, mikrotik.Setting{Key: mikrotik.KeyFrequency, Value: fmt.Sprint(*a.Channel)}), append(what, "channel")
		}
	}
	if a.Width != nil && *a.Width != r.Width {
		if r.Master != "" {
			return nil, nil, errors.New("this network shares " + r.Master + "'s channel: change it there")
		}
		if *a.Width == "" {
			set = append(set, mikrotik.Setting{Key: mikrotik.KeyWidth, Unset: true})
		} else {
			set = append(set, mikrotik.Setting{Key: mikrotik.KeyWidth, Value: *a.Width})
		}
		what = append(what, "width")
	}
	if a.On != nil && *a.On == r.Disabled {
		v := "true"
		w := "switched off"
		if *a.On {
			v, w = "false", "switched on"
		}
		set, what = append(set, mikrotik.Setting{Key: mikrotik.KeyDisabled, Value: v}), append(what, w)
	}
	for _, x := range set {
		if err := x.Check(); err != nil {
			return nil, nil, err
		}
	}
	return set, what, nil
}

// check refuses a change that could not be sent, whatever the AP has now.
func (a apChange) check() error {
	var set []mikrotik.Setting
	if a.SSID != nil {
		set = append(set, mikrotik.Setting{Key: mikrotik.KeySSID, Value: *a.SSID})
	}
	if a.Passphrase != nil {
		set = append(set, mikrotik.Setting{Key: mikrotik.KeyPassphrase, Value: *a.Passphrase})
	}
	if a.Channel != nil && *a.Channel != 0 {
		set = append(set, mikrotik.Setting{Key: mikrotik.KeyFrequency, Value: fmt.Sprint(*a.Channel)})
	}
	if a.Width != nil && *a.Width != "" {
		set = append(set, mikrotik.Setting{Key: mikrotik.KeyWidth, Value: *a.Width})
	}
	for _, x := range set {
		if err := x.Check(); err != nil {
			return err
		}
	}
	if len(set) == 0 && a.On == nil && a.Channel == nil && a.Width == nil {
		return errors.New("nothing to change")
	}
	return nil
}

func (s *apStore) persistPendingLocked() {
	if s.pending == nil {
		os.Remove(s.pendingPath())
		return
	}
	if err := writeJSON0600(s.pendingPath(), s.pending); err != nil {
		s.logf("the change waiting could not be written down: %v", err)
	}
}

func (s *apStore) armLocked() {
	if s.timer != nil {
		s.timer.Stop()
	}
	tok := s.pending.Token
	s.timer = time.AfterFunc(time.Until(s.pending.Deadline), func() { s.expire(tok) })
}

func (s *apStore) clearLocked() *apPending {
	p := s.pending
	s.pending = nil
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.persistPendingLocked()
	return p
}

func (s *apStore) expire(token string) {
	s.mu.Lock()
	if s.pending == nil || s.pending.Token != token {
		s.mu.Unlock()
		return
	}
	p := s.clearLocked()
	s.mu.Unlock()
	go s.undo(p, "not kept within the window")
}

/* undo puts a change back, trying again while the AP does not answer --
 * three tries -- and says what became of it. */
func (s *apStore) undo(p *apPending, reason string) error {
	defer func() { go s.resync("after a change was undone") }()
	if p.Kind == "guest" {
		return s.undoGuest(p, reason)
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	var err error
	for try := 0; try < 3; try++ {
		if try > 0 {
			time.Sleep(s.cfg.UndoRetry)
		}
		s.mu.Lock()
		r, ok := s.find(p.AP)
		s.mu.Unlock()
		if !ok {
			err = errors.New("the access point was forgotten")
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.ReadTimeout*3)
		c := s.client(r)
		err = c.Apply(ctx, p.Package, p.Radio, p.Undo)
		c.Close()
		cancel()
		if err == nil || isRefusal(err) {
			break
		}
	}
	s.forgetReading(p.AP)
	rec := AuditRecord{Module: "ap", Verb: "ap.wifi.rollback", Actor: p.Actor, Result: "ok",
		Detail: reason + ": " + p.RadioName + " (" + strings.Join(p.What, ", ") + ")"}
	if err != nil {
		rec.Result, rec.Detail = "error", rec.Detail+": "+err.Error()
		s.logf("the change to %s could not be undone: %v", p.RadioName, err)
	} else {
		s.logf("the change to %s was undone: %s", p.RadioName, reason)
	}
	if s.cfg.Auditor != nil {
		s.cfg.Auditor.Write(rec)
	}
	settled.add(Settlement{Subject: "ap", Scope: p.AP, Outcome: "undone", Reason: reason, Actor: p.Actor, Note: p.Note, Failed: err != nil})
	return err
}

// isRefusal: the AP answered and said no, which trying again will not change.
func isRefusal(err error) bool {
	var e *mikrotik.Error
	return errors.As(err, &e) || errors.Is(err, mikrotik.ErrPin)
}

// recover is the broker starting with a change waiting: its timer again, or its undo now.
func (s *apStore) recover() {
	b, err := os.ReadFile(s.pendingPath())
	if err != nil {
		return
	}
	var p apPending
	if err := json.Unmarshal(b, &p); err != nil || p.Token == "" {
		s.logf("an unreadable change waiting, removed: %v", err)
		os.Remove(s.pendingPath())
		return
	}
	if time.Until(p.Deadline) <= 0 {
		os.Remove(s.pendingPath())
		s.logf("a change to %s from %s was never kept; undoing it", p.RadioName, p.Actor)
		go s.undo(&p, "not kept before the broker restarted")
		return
	}
	s.mu.Lock()
	s.pending = &p
	s.armLocked()
	s.mu.Unlock()
	s.logf("waiting again on a change to %s from %s, %s left", p.RadioName, p.Actor, time.Until(p.Deadline).Round(time.Second))
}

func (s *apStore) load() error {
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		s.file = apFile{Version: apFileVersion}
		return nil
	}
	if err != nil {
		return err
	}
	var f apFile
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("%s: %w", s.path(), err)
	}
	if f.Version > apFileVersion {
		return fmt.Errorf("%s is version %d; this panel reads %d", s.path(), f.Version, apFileVersion)
	}
	f.Version = apFileVersion
	s.file = f
	return nil
}

type apAddArgs struct {
	Address  string `json:"address"`
	User     string `json:"user"`
	Password string `json:"password"`
	// MAC is a new AP's, as the panel's leases have it (1.218.0): its address is kept for it.
	MAC string `json:"mac,omitempty"`
	// Setup takes a new AP over as the panel's access point (1.218.0; ap_setup.go).
	Setup *apSetup `json:"setup,omitempty"`
}

func (s *apStore) parse(addr string) (netip.Addr, uint16, error) {
	if s.cfg.AnyAddress {
		if ap, err := netip.ParseAddrPort(strings.TrimSpace(addr)); err == nil {
			return ap.Addr(), ap.Port(), nil
		}
	}
	return mikrotik.ParseAddr(addr)
}

func plainText(s string, max int) bool {
	if len(s) > max {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// RegisterAPVerbs adds the ap verbs and resumes a change left waiting.
func RegisterAPVerbs(reg *Registry, cfg APConfig) error {
	_, err := registerAPVerbs(reg, cfg)
	return err
}

func registerAPVerbs(reg *Registry, cfg APConfig) (*apStore, error) {
	if cfg.StateDir == "" {
		return nil, errors.New("ap: no state directory")
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = 6 * time.Second
	}
	if cfg.SetupTimeout == 0 {
		cfg.SetupTimeout = 90 * time.Second
	}
	if cfg.Fresh == 0 {
		cfg.Fresh = 8 * time.Second
	}
	if cfg.UndoRetry == 0 {
		cfg.UndoRetry = 10 * time.Second
	}
	if cfg.BackTries == 0 {
		cfg.BackTries = 8
	}
	if cfg.BackWait == 0 {
		cfg.BackWait = 3 * time.Second
	}
	if cfg.ResyncEvery == 0 {
		cfg.ResyncEvery = 15 * time.Minute
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	s := &apStore{cfg: cfg, readings: map[string]*apReading{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.recover()
	needs := []UnveilPath{{Path: cfg.StateDir, Perms: "rwc"}}

	reg.Add(&Verb{
		Name: "ap.list", Module: "ap",
		Summary:    "The access points: each one's name, model and version, its Wi-Fi networks, and the devices on them.",
		HighVolume: true,
		Needs:      needs,
		Validate: func(args json.RawMessage) error {
			var a apListArgs
			if t := strings.TrimSpace(string(args)); t != "" && t != "null" && json.Unmarshal(args, &a) != nil {
				return proto.Errorf(proto.CodeBadArgs, "expected {\"fresh\": bool, \"seen\": [...]}")
			}
			if a.Seen != nil && len(*a.Seen) > 64 {
				return proto.Errorf(proto.CodeBadArgs, "at most 64 MikroTiks seen")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a apListArgs
			json.Unmarshal(req.Args, &a)
			aps := s.list(ctx, a.Fresh)
			s.mu.Lock()
			guest := s.guestLocked()
			s.mu.Unlock()
			out := map[string]any{"aps": aps, "pending": s.info(), "channels": apChannels(), "widths": mikrotik.Widths,
				"guest": guest, "networks": s.netsOn(), "vlans": s.vlans()}
			if a.Seen != nil {
				out["found"] = s.found(*a.Seen)
				out["offer"] = s.offer(aps)
			}
			return out, nil
		},
	})

	reg.Add(&Verb{
		Name: "ap.add", Module: "ap",
		Summary: "Set the panel up on a MikroTik access point with its admin login, which is then forgotten.",
		Mutates: true, Sensitive: true,
		Needs: needs,
		Validate: func(args json.RawMessage) error {
			var a apAddArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "expected an address, a user and a password")
			}
			if _, _, err := s.parse(a.Address); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			if a.User == "" || !plainText(a.User, 64) || !plainText(a.Password, 128) {
				return proto.Errorf(proto.CodeBadArgs, "the access point's admin user and password are needed")
			}
			if a.MAC != "" && !macOK(a.MAC) {
				return proto.Errorf(proto.CodeBadArgs, "that is not a hardware address")
			}
			if a.Setup != nil {
				if err := a.Setup.check(); err != nil {
					return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
				}
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a apAddArgs
			json.Unmarshal(args, &a)
			if addr, port, err := s.parse(a.Address); err == nil {
				if port != 0 {
					return "the access point at " + mikrotik.HostPort(addr, port)
				}
				return "the access point at " + addr.String()
			}
			return ""
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a apAddArgs
			json.Unmarshal(req.Args, &a)
			addr, port, _ := s.parse(a.Address)
			key := addr.String()
			if port != 0 {
				key = mikrotik.HostPort(addr, port)
			}
			s.mu.Lock()
			n := len(s.file.APs)
			var again *apRecord
			for i := range s.file.APs {
				if s.file.APs[i].Addr == key {
					r := s.file.APs[i]
					again = &r
				}
			}
			busy := s.pending != nil && again != nil && s.pending.AP == again.ID
			s.mu.Unlock()
			if again == nil && n >= maxAPs {
				return nil, proto.Errorf(proto.CodeFailed, "the panel looks after up to %d access points", maxAPs)
			}
			if busy {
				return nil, proto.Errorf(proto.CodeFailed, "a change to this access point is waiting to be kept or undone")
			}
			var plan *mikrotik.Plan
			if a.Setup != nil {
				p, err := s.plan(ctx, *a.Setup)
				if err != nil {
					return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
				}
				plan = &p
			}
			bctx, cancel := context.WithTimeout(ctx, cfg.SetupTimeout)
			defer cancel()
			acct, err := mikrotik.Bootstrap(bctx, mikrotik.Login{Addr: addr, Port: port, HTTPPort: cfg.HTTPPort, User: a.User, Pass: a.Password})
			if err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			rec := apRecord{Addr: key, Account: *acct, Added: time.Now().UTC(), By: req.Actor.User}
			replaced := false
			for i := range s.file.APs {
				if s.file.APs[i].Addr == key {
					rec.ID, rec.Added = s.file.APs[i].ID, s.file.APs[i].Added
					s.file.APs[i] = rec
					replaced = true
				}
			}
			if !replaced {
				var id [5]byte
				if _, err := rand.Read(id[:]); err != nil {
					return nil, err
				}
				rec.ID = hex.EncodeToString(id[:])
				s.file.APs = append(s.file.APs, rec)
			}
			delete(s.readings, rec.ID)
			if err := s.saveLocked(); err != nil {
				return nil, fmt.Errorf("the access point is set up, and could not be written down: %w", err)
			}
			s.logf("set up %s (%s, %s)", key, acct.Board, acct.Identity)
			out := map[string]any{"ok": true, "id": rec.ID, "name": acct.Identity, "board": acct.Board, "version": acct.Version,
				"made": acct.Made, "again": replaced}
			if plan != nil {
				// The AP's own settings, with the lock let go: it takes a while.
				s.mu.Unlock()
				steps := s.takeOver(bctx, rec, *plan, addr, a.MAC)
				s.mu.Lock()
				delete(s.readings, rec.ID)
				if plan.Identity != "" {
					out["name"] = plan.Identity
					for i := range s.file.APs {
						if s.file.APs[i].ID == rec.ID {
							s.file.APs[i].Account.Identity = plan.Identity
						}
					}
					if err := s.saveLocked(); err != nil {
						s.logf("its new name could not be written down: %v", err)
					}
				}
				out["steps"] = steps
			}
			// A new AP carries what the others do (1.223.0).
			go s.resync("a new access point")
			return out, nil
		},
	})

	s.registerSetup(reg, needs)
	s.registerNetworks(reg, needs)
	if cfg.ResyncEvery > 0 {
		go func() {
			for range time.Tick(cfg.ResyncEvery) {
				s.resync("made to match again")
			}
		}()
	}

	reg.Add(&Verb{
		Name: "ap.forget", Module: "ap",
		Summary: "Forget an access point: the panel's login for it is deleted. Its account on the AP stays, for its owner to remove.",
		Mutates: true,
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			var a struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(args, &a) != nil || !apIDOK(a.ID) {
				return proto.Errorf(proto.CodeBadArgs, "which access point?")
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a struct {
				ID string `json:"id"`
			}
			json.Unmarshal(args, &a)
			if r, ok := s.lookup(a.ID); ok {
				return "the access point at " + r.Addr
			}
			return ""
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				ID string `json:"id"`
			}
			json.Unmarshal(req.Args, &a)
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.pending != nil && s.pending.AP == a.ID {
				return nil, proto.Errorf(proto.CodeFailed, "a change to this access point is waiting to be kept or undone")
			}
			kept := s.file.APs[:0:0]
			found := false
			for _, r := range s.file.APs {
				if r.ID == a.ID {
					found = true
					continue
				}
				kept = append(kept, r)
			}
			if !found {
				return nil, proto.Errorf(proto.CodeFailed, "no such access point")
			}
			s.file.APs = kept
			delete(s.readings, a.ID)
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		},
	})

	reg.Add(&Verb{
		Name: "ap.wifi.commit", Module: "ap",
		Summary: "Change an access point's Wi-Fi network -- its name, password, channel, on or off -- to be kept or undone.",
		Mutates: true, Sensitive: true,
		Needs: needs,
		Validate: func(args json.RawMessage) error {
			var a apChange
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "expected the change: %v", err)
			}
			if !apIDOK(a.AP) || !radioIDOK(a.Radio) {
				return proto.Errorf(proto.CodeBadArgs, "which access point, and which of its networks?")
			}
			if a.WindowSec != 0 {
				w := time.Duration(a.WindowSec) * time.Second
				if w < MinConfirmWindow || w > MaxConfirmWindow {
					return proto.Errorf(proto.CodeBadArgs, "the window must be between %s and %s", MinConfirmWindow, MaxConfirmWindow)
				}
			}
			if err := a.check(); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a apChange
			json.Unmarshal(args, &a)
			var what []string
			if a.SSID != nil {
				what = append(what, "name")
			}
			if a.Passphrase != nil {
				what = append(what, "password")
			}
			if a.Channel != nil {
				what = append(what, "channel")
			}
			if a.On != nil {
				what = append(what, "on or off")
			}
			if a.Width != nil {
				what = append(what, "width")
			}
			r, _ := s.lookup(a.AP)
			return r.Account.Identity + " (" + r.Addr + ") " + a.Radio + ": " + strings.Join(what, ", ")
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a apChange
			json.Unmarshal(req.Args, &a)
			s.changing.Lock()
			defer s.changing.Unlock()
			s.mu.Lock()
			busy := s.pending != nil
			r, ok := s.find(a.AP)
			s.mu.Unlock()
			if busy {
				return nil, proto.Errorf(proto.CodeFailed, "a change to an access point's Wi-Fi is waiting to be kept or undone")
			}
			if !ok {
				return nil, proto.Errorf(proto.CodeFailed, "no such access point")
			}
			st, err := s.read(ctx, r, true)
			if err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", problemWords(err))
			}
			if st.ReadOnly || (st.Package != "wifi" && st.Package != "wifiwave2") {
				return nil, proto.Errorf(proto.CodeFailed, "the panel does not change this access point's Wi-Fi: it runs RouterOS's older wireless package")
			}
			var radio *mikrotik.Radio
			for i := range st.Radios {
				if st.Radios[i].ID == a.Radio {
					radio = &st.Radios[i]
				}
			}
			if radio == nil {
				return nil, proto.Errorf(proto.CodeFailed, "the access point has no such network now")
			}
			if radio.Guest {
				return nil, proto.Errorf(proto.CodeFailed, "this is Wi-Fi for guests: change it there")
			}
			if radio.Mode != "ap" {
				return nil, proto.Errorf(proto.CodeFailed, "%s connects to another network rather than giving one: the panel leaves it be", radio.Name)
			}
			set, what, err := a.settings(*radio)
			if err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			if len(set) == 0 {
				return map[string]any{"ok": false, "problem": "That is how it is already."}, nil
			}
			keys := make([]string, len(set))
			for i, x := range set {
				keys[i] = x.Key
			}
			c := s.client(r)
			defer c.Close()
			actx, cancel := context.WithTimeout(context.Background(), cfg.ReadTimeout*3)
			defer cancel()
			undo, err := c.Current(actx, st.Package, radio.ID, keys)
			if err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", problemWords(err))
			}
			if err := c.Apply(actx, st.Package, radio.ID, set); err != nil {
				// Part of it may be made: put it all back, then say why.
				if uerr := c.Apply(actx, st.Package, radio.ID, undo); uerr != nil {
					s.logf("a refused change to %s could not be put back: %v", radio.Name, uerr)
				}
				s.forgetReading(r.ID)
				var e *mikrotik.Error
				if errors.As(err, &e) {
					return map[string]any{"ok": false, "problem": "The access point refused it: " + strings.TrimSpace(e.Detail+" "+e.Message)}, nil
				}
				return nil, proto.Errorf(proto.CodeFailed, "%s", problemWords(err))
			}
			s.forgetReading(r.ID)
			window := 180 * time.Second
			if a.WindowSec != 0 {
				window = time.Duration(a.WindowSec) * time.Second
			}
			tok, err := secret.Token(16)
			if err != nil {
				c.Apply(actx, st.Package, radio.ID, undo)
				return nil, err
			}
			name := st.Identity
			if name == "" {
				name = r.Addr
			}
			now := time.Now()
			s.mu.Lock()
			s.pending = &apPending{Token: tok, AP: r.ID, Radio: radio.ID, RadioName: name + " " + radio.Name + " (" + radio.SSID + ")",
				Package: st.Package, Undo: undo, What: what, Deadline: now.Add(window), CommittedAt: now, Actor: req.Actor.User,
				Note: name + ", " + radio.Name + ": " + strings.Join(what, ", ")}
			s.persistPendingLocked()
			s.armLocked()
			info := s.infoLocked()
			s.mu.Unlock()
			return map[string]any{"ok": true, "pending": info, "what": what}, nil
		},
	})

	tokenOf := func(args json.RawMessage) error {
		var a tokenArgs
		if err := json.Unmarshal(args, &a); err != nil || a.Token == "" {
			return proto.Errorf(proto.CodeBadArgs, "a token is required")
		}
		return nil
	}
	reg.Add(&Verb{
		Name: "ap.wifi.pending", Module: "ap",
		Summary:    "Report an access point's Wi-Fi change awaiting confirmation, if there is one.",
		HighVolume: true,
		Needs:      needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"pending": s.info()}, nil
		},
	})
	reg.Add(&Verb{
		Name: "ap.wifi.confirm", Module: "ap",
		Summary: "Keep the access point's Wi-Fi change.", Mutates: true, Needs: needs, Validate: tokenOf,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			s.mu.Lock()
			if s.pending == nil {
				s.mu.Unlock()
				return nil, proto.Errorf(proto.CodeFailed, "no change is awaiting confirmation")
			}
			if !secret.EqualConst(s.pending.Token, a.Token) {
				s.mu.Unlock()
				return nil, proto.Errorf(proto.CodeFailed, "that is not the token for the change awaiting confirmation")
			}
			p := s.clearLocked()
			s.mu.Unlock()
			settled.add(Settlement{Subject: "ap", Scope: p.AP, Outcome: "kept", Actor: p.Actor, Note: p.Note})
			// A device sorted while it waited is moved now.
			go s.resync("after a change was kept")
			s.logf("the change to %s was kept", p.RadioName)
			return map[string]any{"ok": true}, nil
		},
	})
	reg.Add(&Verb{
		Name: "ap.wifi.extend", Module: "ap",
		Summary: "Hold the access point's Wi-Fi change unconfirmed for longer.", Mutates: true, Needs: needs, Validate: tokenOf,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.pending == nil || !secret.EqualConst(s.pending.Token, a.Token) {
				return nil, proto.Errorf(proto.CodeFailed, "no such change is awaiting confirmation")
			}
			ceiling := s.pending.CommittedAt.Add(MaxConfirmWindow)
			want := time.Now().Add(DefaultConfirmWindow)
			if want.After(ceiling) {
				want = ceiling
			}
			if !want.After(s.pending.Deadline) {
				return map[string]any{"ok": false, "problem": fmt.Sprintf("this change cannot be held longer than %s in total, and already is",
					MaxConfirmWindow), "pending": s.infoLocked()}, nil
			}
			s.pending.Deadline = want
			s.persistPendingLocked()
			s.armLocked()
			return map[string]any{"ok": true, "pending": s.infoLocked()}, nil
		},
	})
	reg.Add(&Verb{
		Name: "ap.wifi.rollback", Module: "ap",
		Summary: "Undo the access point's Wi-Fi change now, without waiting.", Mutates: true, Needs: needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			s.mu.Lock()
			if s.pending == nil {
				s.mu.Unlock()
				return nil, proto.Errorf(proto.CodeFailed, "no change is awaiting confirmation")
			}
			p := s.clearLocked()
			s.mu.Unlock()
			reason := a.Reason
			if reason == "" {
				reason = "asked for by " + req.Actor.User
			}
			if err := s.undo(p, reason); err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "the change could not be undone: %s", problemWords(err))
			}
			return map[string]any{"ok": true}, nil
		},
	})
	return s, nil
}
