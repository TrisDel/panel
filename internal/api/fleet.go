package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/fleet"
	"panel/internal/httpx"
	"panel/internal/relay"
	"panel/internal/store"
)

/* The fleet, step 4b (1.101.0; design/appliances.md, "The fleet" and
 * decisions 32-35, 44-47): this panel's identity, the others found on the
 * network, and pairing.
 *
 * # THE TRANSPORT
 *
 * The panel's own TLS port (the design's "Transport"). A connection that
 * asks for the name fleet.ServerName is answered with this panel's
 * identity rather than the web certificate, and must present one of its
 * own: that connection serves /fleet/v1/ and nothing else, and /fleet/v1/
 * is served on no other. Never on the internet side of a router.
 *
 * # PAIRING (decisions 33, 44)
 *
 * An administrator on B asks for a code; an administrator on A types it.
 * A meets B, each presenting its identity, and each proves it knows the
 * code with a proof bound to that one TLS session (package fleet). Both
 * pin the other's key; both see the other. Revocable from either side.
 *
 * # WHAT A PAIRED PANEL SAYS (decision 47)
 *
 * Its facts: name, version, modules, and its status line. Read while the
 * Panels page is open -- and in 4c while a Home showing its cards is --
 * and the last answer kept, said when old (decision 34).
 */

const fleetChannel = "core.fleet"

type fleetState struct {
	id   *fleet.Identity
	mdns *fleet.MDNS
	name string
	port int

	mu      sync.Mutex
	router  bool            // Router is on: the fleet is for the LAN side only
	known   bool            // a router's sides have been read
	lan     map[string]bool // a router's LAN interfaces: where it is spoken
	reading map[string]bool
	// failed: when asking a paired panel last failed at every address
	// (1.125.2), so the household page can tell "not answering" from
	// "not asked lately". An answer since is told by last_seen.
	failed map[string]time.Time
	misses map[string]int // "code|address" -> wrong proofs

	looking, again bool // fleetNetChanged, one at a time
}

// perAddressTries is how many wrong proofs one address may give a code.
const perAddressTries = 3

func (f *fleetState) mayTry(code, addr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.misses[code+"|"+addr] < perAddressTries
}

func (f *fleetState) missed(code, addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.misses == nil || len(f.misses) > 1000 {
		f.misses = map[string]int{}
	}
	f.misses[code+"|"+addr]++
}

func (s *Server) fleetReady() *fleetState {
	s.fleetMu.Lock()
	defer s.fleetMu.Unlock()
	return s.fleetS
}

func (s *Server) fleetChanged() {
	_ = s.cfg.Hub.Publish(fleetChannel, "changed", map[string]any{})
}

/* StartFleet makes or reads this panel's identity and starts mDNS. A panel
 * whose identity cannot be had runs without a fleet, and says so. */
func (s *Server) StartFleet(ctx context.Context, dir string, port int) error {
	id, err := fleet.LoadOrCreate(dir)
	if err != nil {
		return err
	}
	name, _ := os.Hostname()
	if name == "" {
		name = "panel"
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	f := &fleetState{id: id, name: name, port: port, reading: map[string]bool{}, failed: map[string]time.Time{}}
	f.mdns = fleet.NewMDNS(fleet.Announce{
		Instance: name + "-" + strings.ToUpper(id.Fingerprint[:4]),
		Port:     port,
		TXT:      s.fleetTXT(f),
	}, func(ifc net.Interface) bool { return s.speakOn(f, ifc) }, func() {
		s.fleetFoundChanged(ctx, f)
	})
	s.fleetMu.Lock()
	s.fleetS = f
	s.fleetMu.Unlock()
	s.refreshWAN(ctx, f)
	go func() {
		if err := f.mdns.Run(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Printf("fleet: mDNS is not running: %v; this panel cannot find others or be found", err)
		}
	}()
	go s.fleetLoop(ctx, f)
	go s.followReleases(ctx, f)
	go s.throughLoop(ctx, f)
	go s.requestsLoop(ctx, f) // what this panel asked, settled (1.182.0)
	s.startAccounts(ctx, f)
	return nil
}

// maxAccountSet is the most a set of accounts may be, sent or answered.
const maxAccountSet = 4 << 20

// fleetTXT is what this panel says about itself on the network.
func (s *Server) fleetTXT(f *fleetState) map[string]string {
	var mods []string
	for _, m := range s.cfg.Modules.List() {
		if m.Enabled {
			mods = append(mods, m.ID)
		}
	}
	sort.Strings(mods)
	return map[string]string{"v": "1", "name": f.name, "fp": f.id.Fingerprint,
		"ver": s.cfg.Version, "mods": strings.Join(mods, ",")}
}

/* speakOn is where mDNS is spoken: the machine's own networks, never a
 * tunnel, a container's bridge or a VPN. On a router, only its LAN side --
 * named, not "whatever is not the uplink": an uplink behind PPPoE or a
 * VLAN, or a second one for failover, is not the LAN either -- and nowhere
 * until its sides are known. A device that is not a router is on one
 * network and has no internet side of its own. */
func (s *Server) speakOn(f *fleetState, ifc net.Interface) bool {
	for _, p := range []string{"wg", "tun", "tap", "veth", "docker", "virbr", "ppp", "wwan"} {
		if strings.HasPrefix(ifc.Name, p) {
			return false
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.router {
		return true
	}
	return f.known && f.lan[ifc.Name]
}

/* refreshWAN reads which side is which: the net module's word, on a router.
 * Not known -- the net module not answering at start -- is not "open": the
 * fleet stays off a router's networks until it is. */
func (s *Server) refreshWAN(ctx context.Context, f *fleetState) {
	/* Every release ships the Router module; one without it (a test, a
	 * build of a part) is a device on one network. */
	router, known := s.cfg.Modules.Get("router")
	isRouter := known && router.Enabled
	lan := map[string]bool{}
	read := false
	if isRouter {
		var ov struct {
			Facts []struct {
				Interface string `json:"interface"`
				Role      string `json:"role"`
			} `json:"facts"`
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.moduleGetAs(cctx, "net", "/overview", "net.access", &ov)
		cancel()
		if err == nil {
			read = true
			for _, fa := range ov.Facts {
				if fa.Role == "lan" {
					lan[fa.Interface] = true
				}
			}
			/* Never on the Isolated or Guest network (1.198.1): their
			 * devices are not to learn the home has a panel. Not read, and
			 * none is spoken on. */
			var nets struct {
				Networks []struct {
					Iface string `json:"iface"`
				} `json:"networks"`
			}
			var nerr error = errors.New("no broker")
			if s.cfg.Broker != nil {
				cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				nerr = s.cfg.Broker.Call(cctx, "core.networks.state", map[string]any{}, proto.Actor{User: "fleet"}, &nets)
				cancel()
			}
			for _, n := range nets.Networks {
				delete(lan, n.Iface)
			}
			if nerr != nil {
				// Not known: a VLAN of a LAN port is taken for one of them.
				for ifc := range lan {
					if i := strings.LastIndexByte(ifc, '.'); i > 0 && lan[ifc[:i]] {
						delete(lan, ifc)
					}
				}
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.router = isRouter
	if !isRouter {
		f.known, f.lan = true, nil
		return
	}
	if read {
		f.known, f.lan = true, lan
	} else if !f.known {
		f.lan = nil
	}
	// Read before and not now: what was known stands.
}

/* fleetNetChanged: Router was switched, or the kernel said a link, an
 * address or a route changed. Which interface is the uplink, and which
 * mDNS is spoken on, are looked at again now. */
func (s *Server) fleetNetChanged(ctx context.Context) {
	f := s.fleetReady()
	if f == nil {
		return
	}
	/* One look at a time, and one more if asked meanwhile: a link going
	 * up and down is many events and needs one answer. */
	f.mu.Lock()
	if f.looking {
		f.again = true
		f.mu.Unlock()
		return
	}
	f.looking = true
	f.mu.Unlock()
	go func() {
		for {
			s.refreshWAN(ctx, f)
			f.mdns.Rejoin()
			f.mu.Lock()
			if !f.again {
				f.looking = false
				f.mu.Unlock()
				return
			}
			f.again = false
			f.mu.Unlock()
		}
	}()
}

/* onWAN says whether a connection reached a router other than on its LAN
 * side -- by the address it was made to, which must be one of a LAN
 * interface's -- or reached a router whose sides are not known yet. The
 * fleet is answered on neither. (The firewall already keeps the panel's
 * port to the LAN; this does not rely on it.) */
func (s *Server) onWAN(f *fleetState, r *http.Request) bool {
	f.mu.Lock()
	router, known := f.router, f.known
	lan := make([]string, 0, len(f.lan))
	for n := range f.lan {
		lan = append(lan, n)
	}
	f.mu.Unlock()
	/* Through the relay (1.151.0): another panel that joined it is the
	 * fleet's; a browser from outside is the internet's, router or not. */
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(relay.Addr); ok {
		return la.Kind != relay.KindSite
	}
	if !router {
		return false
	}
	if !known {
		return true
	}
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if la == nil {
		return true
	}
	host, _, _ := net.SplitHostPort(la.String())
	ip := net.ParseIP(host)
	if ip == nil {
		return true
	}
	for _, name := range lan {
		ifc, err := net.InterfaceByName(name)
		if err != nil {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
				return false
			}
		}
	}
	return true
}

/* fleetLoop keeps what is announced current, and -- while somebody has the
 * Panels page open -- the paired panels' facts and the list of those found. */
func (s *Server) fleetLoop(ctx context.Context, f *fleetState) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n++
		f.mdns.SetTXT(s.fleetTXT(f))
		if n%3 == 0 {
			s.refreshWAN(ctx, f)
		}
		if s.cfg.Hub.Listeners(fleetChannel) > 0 {
			if n%3 == 0 {
				s.readPeers(ctx, f, false)
			}
			if n%9 == 0 {
				// The found list's records last two minutes: asked again
				// before they run out, while somebody is looking.
				f.mdns.Query()
			}
		}
	}
}

/* fleetFoundChanged: a panel appeared, went, or moved. The page is told;
 * nothing is written. What a panel announces is anybody's to announce --
 * its fingerprint is public -- so a paired panel's address is changed
 * only once it has answered there with its pinned key (readPeer). */
func (s *Server) fleetFoundChanged(ctx context.Context, f *fleetState) {
	s.fleetChanged()
}

// --- the fleet's own endpoints ---------------------------------------------

// Facts is what a panel says about itself to the panels paired with it.
type Facts struct {
	V           int              `json:"v"`
	Name        string           `json:"name"`
	Fingerprint string           `json:"fingerprint"`
	Version     string           `json:"version"`
	Modules     []FactModule     `json:"modules"`
	Status      FactStatus       `json:"status"`
	UptimeSec   int64            `json:"uptime_sec,omitempty"`
	At          time.Time        `json:"at"`
	Cards       map[string]int64 `json:"-"`
	// Features is what it can do beyond seeing (1.113.0): "accounts".
	Features []string `json:"features,omitempty"`
	// Release is the release it can pass on to a panel sharing accounts (1.120.0).
	Release *FactRelease `json:"release,omitempty"`
	/* Staged is a version waiting here to be installed (1.232.0): the
	 * other panels' Home says so on this one's card. */
	Staged string `json:"staged,omitempty"`
}

type FactModule struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FactStatus is a panel's status line (decision 47).
type FactStatus struct {
	Level    string   `json:"level"` // "good", "bad", "unknown"
	Title    string   `json:"title"`
	Problems []string `json:"problems,omitempty"`
}

/* statusLine is this panel's status line, as Home's sums it: every card on
 * offer, each asked for now, a problem for each that is bad. */
func (s *Server) statusLine(ctx context.Context) (FactStatus, int64) {
	groups := map[string][]homeEntry{}
	cat := s.homeCatalog()
	for _, e := range cat {
		groups[homeGroup(e)] = append(groups[homeGroup(e)], e)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	got := map[string]cards.Card{}
	var wg sync.WaitGroup
	for _, entries := range groups {
		wg.Add(1)
		go func(entries []homeEntry) {
			defer wg.Done()
			cs := s.askCards(ctx, entries)
			mu.Lock()
			for _, e := range entries {
				if c, ok := cs[e.ID]; ok && c.Type == e.Type && c.Validate() == nil {
					got[e.Key] = c
				}
			}
			mu.Unlock()
		}(entries)
	}
	wg.Wait()
	st := FactStatus{Level: cards.LevelGood, Title: "Everything is working"}
	var uptime int64
	answered := 0
	for _, e := range cat {
		c, ok := got[e.Key]
		if !ok {
			continue
		}
		answered++
		if c.Facts != nil && c.Facts["uptime_sec"] > 0 {
			uptime = int64(c.Facts["uptime_sec"])
		}
		if c.Level == cards.LevelBad {
			msg := c.Msg
			if msg == "" {
				msg = e.Title
			}
			st.Problems = append(st.Problems, msg)
		}
	}
	switch {
	case len(st.Problems) == 1:
		st.Level, st.Title = cards.LevelBad, "One thing needs attention"
	case len(st.Problems) > 1:
		st.Level, st.Title = cards.LevelBad, strconv.Itoa(len(st.Problems))+" things need attention"
	case len(cat) > 0 && answered == 0:
		st.Level, st.Title = "unknown", "Not reporting"
	}
	return st, uptime
}

func (s *Server) myFacts(ctx context.Context, f *fleetState) Facts {
	st, up := s.statusLine(ctx)
	fa := Facts{V: 1, Name: f.name, Fingerprint: f.id.Fingerprint, Version: s.cfg.Version,
		Status: st, UptimeSec: up, At: time.Now().UTC(), Modules: s.myModules(),
		Features: []string{FeatureAccounts, FeatureManage}, Release: s.offeredRelease(ctx), Staged: s.stagedVersion(ctx)}
	return fa
}

/* stagedVersion is the version staged here and not yet installed, or
 * "": one being tried (pending) is not waiting for anybody. */
func (s *Server) stagedVersion(ctx context.Context) string {
	if s.cfg.Broker == nil {
		return ""
	}
	v, err := s.upgradeView(ctx)
	if err != nil || v.Staged == nil || v.Pending != nil || v.Staged.Version == s.cfg.Version {
		return ""
	}
	return cleanText(v.Staged.Version, 40)
}

// myModules is what this panel does, as it tells others: its modules on.
func (s *Server) myModules() []FactModule {
	out := []FactModule{}
	for _, m := range s.cfg.Modules.List() {
		if m.Enabled {
			out = append(out, FactModule{ID: m.ID, Name: m.Name})
		}
	}
	return out
}

// FleetHandler wraps the panel's handler: a fleet connection reaches the
// fleet's endpoints and nothing else, and nothing else reaches them.
func (s *Server) FleetHandler(next http.Handler) http.Handler {
	fl := http.NewServeMux()
	fl.HandleFunc("POST /fleet/v1/pair", s.handleFleetPair)
	// Facts and cards: "see", for a panel seen through another too (1.177.0).
	fl.HandleFunc("GET /fleet/v1/facts", s.fleetSees(s.handleFleetFacts))
	fl.HandleFunc("GET /fleet/v1/cards", s.fleetSees(s.handleFleetCards))
	// Panels seen through another (fleet_through.go, 1.177.0).
	fl.HandleFunc("GET /fleet/v1/panels", s.fleetPinned(s.handleFleetPanels))
	fl.HandleFunc("POST /fleet/v1/panels/changed", s.fleetPinned(s.handleFleetPanelsChanged))
	fl.HandleFunc("GET /fleet/v1/via/{fp}/{what}", s.fleetPinned(s.handleFleetVia))
	// Two-factor across the fleet (totp_fleet.go, 1.177.0).
	fl.HandleFunc("POST /fleet/v1/totp", s.fleetPinned(s.handleFleetTOTP))
	// Requests between panels (fleet_requests.go, 1.180.0).
	fl.HandleFunc("POST /fleet/v1/requests", s.fleetPinned(s.handleFleetRequest))
	fl.HandleFunc("GET /fleet/v1/requests/{id}", s.fleetPinned(s.handleFleetRequestState))
	// A share from the NAS (fleet_shares.go, 1.182.0).
	fl.HandleFunc("GET /fleet/v1/shares", s.fleetPinned(s.handleFleetShares))
	fl.HandleFunc("POST /fleet/v1/requests/{id}/end", s.fleetPinned(s.handleFleetRequestEnd))
	// Backups to the NAS (fleet_backups.go, 1.183.0).
	fl.HandleFunc("POST /fleet/v1/backups", s.fleetPinned(s.handleFleetBackupPut))
	fl.HandleFunc("GET /fleet/v1/backups", s.fleetPinned(s.handleFleetBackupList))
	fl.HandleFunc("GET /fleet/v1/backups/{name}", s.fleetPinned(s.handleFleetBackupGet))
	fl.HandleFunc("POST /fleet/v1/unpair", s.fleetPinned(s.handleFleetUnpair))
	// Sharing accounts (fleet_accounts.go, 1.113.0).
	fl.HandleFunc("POST /fleet/v1/accounts", s.fleetPinned(s.handleFleetAccounts))
	fl.HandleFunc("POST /fleet/v1/share/preview", s.fleetPinned(s.handleFleetSharePreview))
	fl.HandleFunc("POST /fleet/v1/share", s.fleetPinned(s.handleFleetShare))
	fl.HandleFunc("POST /fleet/v1/share/end", s.fleetPinned(s.handleFleetShareEnd))
	// One update for every panel (fleet_release.go, 1.120.0).
	fl.HandleFunc("GET /fleet/v1/release", s.fleetPinned(s.handleFleetRelease))
	// Managed through another panel (fleet_manage.go, 1.114.0).
	fl.HandleFunc("/fleet/v1/proxy/", s.fleetPinned(s.handleFleetProxy(next)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isFleet := r.TLS != nil && r.TLS.ServerName == fleet.ServerName
		if !isFleet {
			if strings.HasPrefix(r.URL.Path, "/fleet/") {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		f := s.fleetReady()
		if f == nil || len(r.TLS.PeerCertificates) == 0 || s.onWAN(f, r) {
			http.Error(w, "not here", http.StatusForbidden)
			return
		}
		limit := int64(64 << 10)
		if r.URL.Path == "/fleet/v1/accounts" || r.URL.Path == "/fleet/v1/backups" {
			limit = maxAccountSet // every account, with its Home layout; a backup (1.183.0)
		}
		// A request carried for an account runs through this panel's own
		// handlers, which set their own limits (an upgrade is megabytes).
		if !strings.HasPrefix(r.URL.Path, "/fleet/v1/proxy/") {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		fl.ServeHTTP(w, r)
	})
}

// FleetTLS answers a fleet connection with this panel's identity.
func (s *Server) FleetTLS(base *tls.Config) *tls.Config {
	c := base.Clone()
	c.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if hello.ServerName != fleet.ServerName {
			return nil, nil
		}
		f := s.fleetReady()
		if f == nil {
			return nil, errors.New("this panel has no fleet identity")
		}
		return &tls.Config{
			Certificates: []tls.Certificate{f.id.Cert},
			// Any certificate: pairing is how an unknown one becomes known,
			// and every other endpoint checks the pin (fleetPinned).
			ClientAuth:             tls.RequireAnyClientCert,
			MinVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			NextProtos:             []string{"http/1.1"},
		}, nil
	}
	return c
}

type peerCtxKey struct{}

// fleetPinned lets through only a panel this one is paired with.
func (s *Server) fleetPinned(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fp := fleet.Fingerprint(r.TLS.PeerCertificates[0])
		p, err := s.cfg.Store.Peer(r.Context(), fp)
		if err != nil || !bytes.Equal(p.Cert, r.TLS.PeerCertificates[0].Raw) {
			http.Error(w, "not paired", http.StatusForbidden)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), peerCtxKey{}, p)))
	}
}

type pairRequest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Port    int    `json:"port"`
	Proof   string `json:"proof"`
}

/* handleFleetPair is the host's side: a panel that knows the code waiting
 * here. Three wrong proofs spend the code. */
func (s *Server) handleFleetPair(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	ctx := r.Context()
	var req pairRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	peer := r.TLS.PeerCertificates[0]
	fp := fleet.Fingerprint(peer)
	if fp == f.id.Fingerprint {
		http.Error(w, "a panel does not pair with itself", http.StatusConflict)
		return
	}
	remote, _, _ := net.SplitHostPort(r.RemoteAddr)
	viaRelay := strings.HasPrefix(r.RemoteAddr, relayAddrPrefix)
	if viaRelay {
		remote = r.RemoteAddr // relay:<the other panel's name>
	}
	/* One answer for "no code waiting" and "not that code": a device on
	 * the network is not told whether there is one to guess at. */
	refuse := func() {
		writeFleetErr(w, http.StatusForbidden, "wrong_code", "That is not a code "+f.name+" is showing.")
	}
	code, _, ok, err := s.cfg.Store.CurrentCode(ctx, time.Now())
	// A code shown to share accounts does not pair (1.113.0).
	if err != nil || !ok || s.cfg.Store.CodePurpose(ctx, code) != store.CodePair {
		refuse()
		return
	}
	/* Three tries per address, twenty in all (the store's count): one
	 * device cannot spend the code for everybody by guessing wrong. */
	if !f.mayTry(code, remote) {
		refuse()
		return
	}
	exp, err := fleet.Exporter(*r.TLS)
	proof, _ := base64.StdEncoding.DecodeString(req.Proof)
	var key []byte
	if err == nil {
		key = fleet.PairKey(code, exp)
	}
	if err != nil || !fleet.CheckProof(key, "joiner", fp, f.id.Fingerprint, proof) {
		f.missed(code, remote)
		s.cfg.Store.MissCode(context.WithoutCancel(ctx), code)
		s.audit(ctx, store.AuditEntry{Actor: "-", Action: "core.fleet.pair", Target: cleanName(req.Name),
			Result: store.ResultDenied, Detail: "the pairing code was wrong", RemoteAddr: remote})
		refuse()
		return
	}
	madeBy := s.cfg.Store.CodeMadeBy(ctx, code)
	if madeBy == "" {
		madeBy = "-"
	}
	s.cfg.Store.SpendCode(context.WithoutCancel(ctx), code)
	name := cleanName(req.Name)
	addr := ""
	if viaRelay {
		addr = remote
	} else if req.Port > 0 && req.Port < 65536 {
		addr = net.JoinHostPort(remote, strconv.Itoa(req.Port))
	}
	if err := s.cfg.Store.PutPeer(ctx, store.Peer{Fingerprint: fp, Cert: peer.Raw, Name: name, Address: addr,
		PairedBy: madeBy}); err != nil {
		http.Error(w, "could not record the pairing", http.StatusInternalServerError)
		return
	}
	// The person who made the code is who let it in.
	s.audit(ctx, store.AuditEntry{Actor: madeBy, Action: "core.fleet.pair", Target: name, Result: store.ResultOK,
		Detail: "paired by this panel's code, from " + name + " (" + fleet.Short(fp) + ")", RemoteAddr: remote})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "Paired with " + name, Detail: "It typed this panel's code · " + fleet.Short(fp)})
	s.fleetChanged()
	s.throughKick()
	writeJSONOK(w, map[string]any{"name": f.name, "version": s.cfg.Version,
		"proof": base64.StdEncoding.EncodeToString(fleet.Proof(key, "host", fp, f.id.Fingerprint))})
}

func (s *Server) handleFleetFacts(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	writeJSONOK(w, s.myFacts(r.Context(), f))
}

// handleFleetUnpair: the other side revoked the pairing.
func (s *Server) handleFleetUnpair(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	s.endPeerStreams(p.Fingerprint)
	s.forgetPeerProxy(p.Fingerprint)
	s.endSharesOf(r.Context(), p.Fingerprint) // what it was given goes (1.182.0)
	if gone, _ := s.cfg.Store.DeletePeer(r.Context(), p.Fingerprint); gone {
		remote, _, _ := net.SplitHostPort(r.RemoteAddr)
		s.audit(r.Context(), store.AuditEntry{Actor: "-", Action: "core.fleet.unpair", Target: p.Name,
			Result: store.ResultOK, Detail: p.Name + " revoked the pairing", RemoteAddr: remote})
		s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
			Text: "No longer paired with " + p.Name, Detail: "It revoked the pairing"})
		s.fleetChanged()
		s.throughKick()
	}
	writeJSONOK(w, map[string]any{"ok": true})
}

func writeJSONOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeFleetErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// cleanName is a name another panel gave itself, fit to show.
func cleanName(n string) string {
	n = cleanText(n, 63)
	if n == "" {
		n = "a panel"
	}
	return n
}

/* cleanText is what another panel said, made fit for a page, the audit
 * trail or a terminal: no control characters (an escape sequence in
 * `panelctl audit tail` is somebody else's cursor), valid UTF-8, and at
 * most max bytes, cut between characters. */
func cleanText(n string, max int) string {
	n = strings.ToValidUTF8(n, "")
	n = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.TrimSpace(n))
	if len(n) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(n[cut]) {
			cut--
		}
		n = n[:cut]
	}
	return n
}

// --- talking to another panel ---------------------------------------------

/* dialFleet meets another panel as this one. pin is the fingerprint it must
 * have; empty only when pairing, and then the certificate met is returned
 * to be checked by the proof. */
func (s *Server) dialFleet(ctx context.Context, f *fleetState, addr, pin string) (*tls.Conn, *x509.Certificate, error) {
	var met *x509.Certificate
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{
		ServerName:             fleet.ServerName,
		Certificates:           []tls.Certificate{f.id.Cert},
		MinVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true,
		NextProtos:             []string{"http/1.1"},
		// No authority: the key is pinned, or checked by the proof.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no certificate")
			}
			c, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			if pin != "" && fleet.Fingerprint(c) != pin {
				return errors.New("that is not the panel this one is paired with: its key is different")
			}
			met = c
			return nil
		},
	}}
	/* Through the relay (1.151.0): the same TLS, inside a connection the
	 * relay joins to the other panel; the key is pinned as on a LAN. */
	if name, ok := strings.CutPrefix(addr, relayAddrPrefix); ok {
		raw, err := s.dialRelay(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		tc := tls.Client(raw, d.Config)
		if err := tc.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, nil, err
		}
		return tc, met, nil
	}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	return conn.(*tls.Conn), met, nil
}

// fleetDo makes one request over a connection already made.
func fleetDo(ctx context.Context, conn *tls.Conn, method, path string, body any, out any) error {
	used := false
	tr := &http.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			if used {
				return nil, errors.New("one request per connection")
			}
			used = true
			return conn, nil
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+fleet.ServerName+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxAccountSet))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return errors.New(cleanText(e.Error.Message, 200))
		}
		return fmt.Errorf("the other panel answered %s", resp.Status)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

/* readPeers asks every paired panel for its facts. force asks even those
 * asked in the last twenty seconds. */
func (s *Server) readPeers(ctx context.Context, f *fleetState, force bool) {
	s.startPeerReads(ctx, f, force).Wait()
}

/* startPeerReads starts readPeers' reads and returns without waiting
 * for them (the household page, 1.125.2). */
func (s *Server) startPeerReads(ctx context.Context, f *fleetState, force bool) *sync.WaitGroup {
	var wg sync.WaitGroup
	// Those seen through another too (1.177.0).
	peers, err := s.seenPeers(ctx)
	if err != nil {
		return &wg
	}
	for _, p := range peers {
		if !force && time.Since(p.FactsAt) < 20*time.Second {
			continue
		}
		f.mu.Lock()
		busy := f.reading[p.Fingerprint]
		f.reading[p.Fingerprint] = true
		f.mu.Unlock()
		if busy {
			continue
		}
		wg.Add(1)
		go func(p store.Peer) {
			defer wg.Done()
			defer func() {
				f.mu.Lock()
				delete(f.reading, p.Fingerprint)
				f.mu.Unlock()
			}()
			s.readPeer(ctx, f, p)
		}(p)
	}
	return &wg
}

// failedAt is when asking a paired panel last failed (zero: never, since this start).
func (f *fleetState) failedAt(fp string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed[fp]
}

/* readPeer asks a paired panel for its facts: at the address recorded, and
 * if it does not answer there, at the one it now announces -- which is
 * recorded only if the panel answers there with its pinned key. The page
 * is told only when something it shows changed. */
func (s *Server) readPeer(ctx context.Context, f *fleetState, p store.Peer) {
	if p.Via != "" {
		s.readFar(ctx, f, p)
		return
	}
	tries := []string{}
	if p.Address != "" {
		tries = append(tries, p.Address)
	}
	for _, fd := range f.mdns.Found() {
		if fd.Fingerprint == p.Fingerprint && fd.Addr != p.Address {
			tries = append(tries, fd.Addr)
		}
	}
	// Away from this network, through the relay both have joined (1.151.0).
	for _, rp := range s.relayPanels() {
		if rp.Fingerprint == p.Fingerprint && relayAddrPrefix+rp.Name != p.Address {
			tries = append(tries, relayAddrPrefix+rp.Name)
		}
	}
	for _, addr := range tries {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		conn, _, err := s.dialFleet(cctx, f, addr, p.Fingerprint)
		if err != nil {
			cancel()
			continue
		}
		var fa Facts
		err = fleetDo(cctx, conn, http.MethodGet, "/fleet/v1/facts", nil, &fa)
		cancel()
		if err != nil {
			continue
		}
		moved := ""
		if addr != p.Address {
			moved = addr
			s.cfg.Logger.Printf("fleet: %s answered at %s, and is recorded there", p.Name, addr)
		}
		b, _ := json.Marshal(fa)
		s.cfg.Store.PeerSeen(context.WithoutCancel(ctx), p.Fingerprint, cleanName(fa.Name), moved, string(b), time.Now())
		wasOnline := !p.LastSeen.IsZero() && time.Since(p.LastSeen) < 90*time.Second
		if moved != "" || !wasOnline || !sameFacts(p.Facts, fa) {
			s.fleetChanged()
		}
		return
	}
	f.mu.Lock()
	f.failed[p.Fingerprint] = time.Now()
	f.mu.Unlock()
}

// sameFacts says whether what a panel said is what it said last, its time
// aside.
func sameFacts(old string, now Facts) bool {
	var was Facts
	if old == "" || json.Unmarshal([]byte(old), &was) != nil {
		return false
	}
	was.At, now.At = time.Time{}, time.Time{}
	a, _ := json.Marshal(was)
	b, _ := json.Marshal(now)
	return bytes.Equal(a, b)
}

// --- the Panels page's endpoints ------------------------------------------

type panelRow struct {
	Fingerprint string       `json:"fingerprint"`
	Short       string       `json:"short"`
	Name        string       `json:"name"`
	Address     string       `json:"address"`
	Version     string       `json:"version,omitempty"`
	Modules     []FactModule `json:"modules,omitempty"`
	ModuleIDs   []string     `json:"module_ids,omitempty"`
	Status      *FactStatus  `json:"status,omitempty"`
	Online      bool         `json:"online"`
	LastSeen    *time.Time   `json:"last_seen,omitempty"`
	PairedAt    *time.Time   `json:"paired_at,omitempty"`
	Interface   string       `json:"interface,omitempty"`
	// Share, CanShare and Accounts: sharing accounts (1.113.0).
	Share     string        `json:"share,omitempty"`
	CanShare  bool          `json:"can_share,omitempty"`
	CanManage bool          `json:"can_manage,omitempty"` // 1.114.1
	Accounts  *peerAccounts `json:"accounts,omitempty"`
	/* A panel seen through another (1.177.0): which, how far, and where it
	 * can be paired with directly, when it is on this network or the
	 * relay. */
	Via         string `json:"via,omitempty"`
	Hops        int    `json:"hops,omitempty"`
	PairAddress string `json:"pair_address,omitempty"`
	// How long it has been up, as it last said (1.179.0, the Fleet page).
	Uptime int64 `json:"uptime_sec,omitempty"`
	// Staged: a version waiting there to be installed, as it last said (1.232.0).
	Staged string `json:"staged,omitempty"`
}

// handleFleet is GET /api/fleet: this panel, the paired ones, and the
// others found on the network. Opening the page asks the network again.
func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.FailHint(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.",
			"The log says why.")
		return
	}
	ctx := r.Context()
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "fleet_failed", "The paired panels could not be read.")
		return
	}
	paired := map[string]bool{}
	rows := []panelRow{}
	for _, p := range peers {
		paired[p.Fingerprint] = true
		row := panelRow{Fingerprint: p.Fingerprint, Short: fleet.Short(p.Fingerprint), Name: p.Name, Address: p.Address}
		pa := p.PairedAt
		row.PairedAt = &pa
		if !p.LastSeen.IsZero() {
			ls := p.LastSeen
			row.LastSeen = &ls
			row.Online = time.Since(p.LastSeen) < 90*time.Second
		}
		var fa Facts
		if p.Facts != "" && json.Unmarshal([]byte(p.Facts), &fa) == nil {
			row.Version, row.Modules, row.Uptime, row.Staged = fa.Version, fa.Modules, fa.UptimeSec, cleanText(fa.Staged, 40)
			st := fa.Status
			row.Status = &st
			row.CanShare = slices.Contains(fa.Features, FeatureAccounts)
			row.CanManage = slices.Contains(fa.Features, FeatureManage)
		}
		row.Share = p.Share
		if p.Share == "accounts" {
			row.Accounts = s.accountsRow(p)
		}
		rows = append(rows, row)
	}
	/* Seen through another (1.177.0, decisions 334-336): their own list.
	 * One that is also on this network, or the relay, can be paired with
	 * directly -- to share accounts with it -- from its row. */
	seen := []panelRow{}
	through, _ := s.cfg.Store.ThroughPeers(ctx)
	seenAt := map[string]int{}
	for _, p := range through {
		row := panelRow{Fingerprint: p.Fingerprint, Short: fleet.Short(p.Fingerprint), Name: p.Name, Address: p.Address,
			Via: p.ViaName, Hops: p.Hops, Share: "see"}
		if !p.LastSeen.IsZero() {
			ls := p.LastSeen
			row.LastSeen = &ls
			row.Online = time.Since(p.LastSeen) < 90*time.Second
		}
		var fa Facts
		if p.Facts != "" && json.Unmarshal([]byte(p.Facts), &fa) == nil {
			row.Version, row.Modules, row.Uptime, row.Staged = fa.Version, fa.Modules, fa.UptimeSec, cleanText(fa.Staged, 40)
			st := fa.Status
			row.Status = &st
		}
		seenAt[p.Fingerprint] = len(seen)
		seen = append(seen, row)
	}
	found := []panelRow{}
	for _, fd := range f.mdns.Found() {
		if paired[fd.Fingerprint] {
			continue
		}
		if i, ok := seenAt[fd.Fingerprint]; ok {
			if seen[i].PairAddress == "" {
				seen[i].PairAddress = fd.Addr
			}
			continue
		}
		found = append(found, panelRow{Fingerprint: fd.Fingerprint, Short: fleet.Short(fd.Fingerprint),
			Name: cleanName(fd.Name), Address: fd.Addr, Version: fd.Version, ModuleIDs: fd.Modules,
			Online: true, Interface: fd.Iface})
	}
	/* And the panels connected to the relay this one joined (1.151.0):
	 * by name, with the key the relay knows them by -- pairing proves it. */
	for _, rp := range s.relayPanels() {
		if i, ok := seenAt[rp.Fingerprint]; ok {
			if seen[i].PairAddress == "" {
				seen[i].PairAddress = relayAddrPrefix + rp.Name
			}
			continue
		}
		if paired[rp.Fingerprint] || slices.ContainsFunc(found, func(x panelRow) bool { return x.Fingerprint == rp.Fingerprint }) {
			continue
		}
		found = append(found, panelRow{Fingerprint: rp.Fingerprint, Short: fleet.Short(rp.Fingerprint),
			Name: rp.Name, Address: relayAddrPrefix + rp.Name, Online: true, Interface: "the relay"})
	}
	var code map[string]any
	if c, exp, ok, _ := s.cfg.Store.CurrentCode(ctx, time.Now()); ok {
		code = map[string]any{"waiting": true, "expires": exp.UTC()}
		if pu := s.cfg.Store.CodePurpose(ctx, c); strings.HasPrefix(pu, "share:") {
			for _, p := range peers {
				if "share:"+p.Fingerprint == pu {
					code["for"] = p.Name
				}
			}
		}
	}
	/* Asked again, in the background: the page follows core.fleet. Not
	 * for Home (?home=1, 1.232.0), which reads the list every minute for
	 * its panel cards and has no need to ask the network each time. */
	if r.URL.Query().Get("home") != "1" {
		go func() {
			bg := context.WithoutCancel(ctx)
			f.mdns.Query()
			s.readPeers(bg, f, false)
		}()
	}
	self := map[string]any{"name": f.name, "fingerprint": f.id.Fingerprint, "short": fleet.Short(f.id.Fingerprint),
		"version": s.cfg.Version, "certificate": certificateRow(s.cfg.CertFingerprint)}
	/* The Fleet page (1.179.0; design/appliances.md, decisions 347-349)
	 * shows this panel beside the others, as they are shown: its status
	 * line, how long it has been up, what it does -- what it tells them.
	 * Asked for (?facts=1): the status line asks every card. */
	if r.URL.Query().Get("facts") == "1" {
		st, up := s.statusLine(ctx)
		self["status"], self["uptime_sec"], self["modules"] = st, up, s.myModules()
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"self":   self,
		"paired": rows, "seen": seen, "found": found, "code": code,
	})
}

// handleFleetCode is POST /api/fleet/code: a code to type on another panel.
func (s *Server) handleFleetCode(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	code, err := fleet.NewCode()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "code_failed", "A code could not be made.")
		return
	}
	user := httpx.User(r.Context())
	who := ""
	if user != nil {
		who = user.Username
	}
	/* For pairing, or -- with share_with, a paired panel -- for sharing
	 * accounts with that panel alone (1.113.0). */
	var req struct {
		ShareWith string `json:"share_with"`
	}
	if r.ContentLength > 0 && !httpx.DecodeJSON(w, r, &req) {
		return
	}
	purpose, detail, forName := store.CodePair, "a pairing code, valid ten minutes", ""
	if req.ShareWith != "" {
		p, err := s.cfg.Store.Peer(r.Context(), req.ShareWith)
		if err != nil {
			httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
			return
		}
		purpose, detail, forName = "share:"+p.Fingerprint, "a code to share accounts with "+p.Name+", valid ten minutes", p.Name
	}
	exp, err := s.cfg.Store.PutCodeFor(r.Context(), code, who, purpose, time.Now())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "code_failed", "A code could not be made.")
		return
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.code", Result: store.ResultOK,
		Detail: detail, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, map[string]any{"code": fleet.Format(code), "expires": exp.UTC(),
		"name": f.name, "short": fleet.Short(f.id.Fingerprint), "for": forName})
}

// handleFleetCodeEnd is DELETE /api/fleet/code: the person closed it.
func (s *Server) handleFleetCodeEnd(w http.ResponseWriter, r *http.Request) {
	s.cfg.Store.EndCode(r.Context())
	who := ""
	if u := httpx.User(r.Context()); u != nil {
		who = u.Username
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.code", Result: store.ResultOK,
		Detail: "the pairing code was taken away", RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleFleetPairWith is POST /api/fleet/pair: pair with the panel at
// address, whose code the person read there.
func (s *Server) handleFleetPairWith(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	var req struct {
		Address     string `json:"address"`
		Fingerprint string `json:"fingerprint"`
		Code        string `json:"code"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	code := fleet.Normalize(req.Code)
	if len(code) != fleet.CodeLen {
		httpx.Fail(w, http.StatusBadRequest, "bad_code", "A pairing code is ten characters, like K7QM-2XWD-9F.")
		return
	}
	if name, ok := strings.CutPrefix(req.Address, relayAddrPrefix); ok {
		if !relay.ValidName(name) {
			httpx.Fail(w, http.StatusBadRequest, "bad_address", "Which panel? Its name is not one.")
			return
		}
	} else if _, _, err := net.SplitHostPort(req.Address); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_address", "Which panel? Its address is missing.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	user := httpx.User(r.Context())
	who := ""
	if user != nil {
		who = user.Username
	}
	fail := func(status int, code, msg string) {
		s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.pair", Target: req.Address,
			Result: store.ResultError, Detail: msg, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
		httpx.Fail(w, status, code, msg)
	}
	conn, met, err := s.dialFleet(ctx, f, req.Address, "")
	if err != nil {
		fail(http.StatusBadGateway, "unreachable", "That panel could not be reached: "+err.Error())
		return
	}
	fp := fleet.Fingerprint(met)
	if fp == f.id.Fingerprint {
		conn.Close()
		fail(http.StatusConflict, "self", "That is this panel.")
		return
	}
	/* The key announced on the network must be the key met: announced
	 * or not, only the proof below makes it trusted, but a difference
	 * here is somebody else answering at that address. */
	if req.Fingerprint != "" && req.Fingerprint != fp {
		conn.Close()
		fail(http.StatusConflict, "different_key", "The panel at that address is not the one announced there. Nothing was paired.")
		return
	}
	exp, err := fleet.Exporter(conn.ConnectionState())
	if err != nil {
		conn.Close()
		fail(http.StatusBadGateway, "tls", "The connection could not be used to pair.")
		return
	}
	var got struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Proof   string `json:"proof"`
	}
	key := fleet.PairKey(code, exp)
	err = fleetDo(ctx, conn, http.MethodPost, "/fleet/v1/pair", pairRequest{
		Name: f.name, Version: s.cfg.Version, Port: f.port,
		Proof: base64.StdEncoding.EncodeToString(fleet.Proof(key, "joiner", f.id.Fingerprint, fp)),
	}, &got)
	if err != nil {
		fail(http.StatusForbidden, "refused", err.Error())
		return
	}
	proof, _ := base64.StdEncoding.DecodeString(got.Proof)
	if !fleet.CheckProof(key, "host", f.id.Fingerprint, fp, proof) {
		fail(http.StatusForbidden, "not_proved", "That panel did not prove it knows the code. Nothing was paired.")
		return
	}
	name := cleanName(got.Name)
	if err := s.cfg.Store.PutPeer(r.Context(), store.Peer{Fingerprint: fp, Cert: met.Raw, Name: name,
		Address: req.Address, PairedBy: who}); err != nil {
		fail(http.StatusInternalServerError, "store", "The pairing could not be recorded here.")
		return
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.pair", Target: name, Result: store.ResultOK,
		Detail:     "paired with " + name + " at " + req.Address + " (" + fleet.Short(fp) + ")",
		RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "Paired with " + name, Detail: "by " + who + " · " + fleet.Short(fp)})
	s.fleetChanged()
	s.throughKick()
	go func() {
		p, err := s.cfg.Store.Peer(context.WithoutCancel(r.Context()), fp)
		if err == nil {
			s.readPeer(context.Background(), f, p)
		}
	}()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "name": name, "fingerprint": fp, "short": fleet.Short(fp)})
}

// handleFleetUnpairWith is DELETE /api/fleet/peers/{fp}: revoke. The other
// panel is told, if it can be reached; either way this one forgets it.
func (s *Server) handleFleetUnpairWith(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	fp := r.PathValue("fp")
	p, err := s.cfg.Store.Peer(r.Context(), fp)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return
	}
	s.endSharesOf(r.Context(), fp) // what it was given goes (1.182.0)
	s.cfg.Store.DeletePeer(r.Context(), fp)
	s.endPeerStreams(fp)
	s.forgetPeerProxy(fp)
	told := false
	if f != nil && p.Address != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if conn, _, err := s.dialFleet(ctx, f, p.Address, fp); err == nil {
			told = fleetDo(ctx, conn, http.MethodPost, "/fleet/v1/unpair", map[string]any{}, nil) == nil
		}
		cancel()
	}
	user := httpx.User(r.Context())
	who := ""
	if user != nil {
		who = user.Username
	}
	detail := "revoked; " + p.Name + " was told"
	if !told {
		detail = "revoked; " + p.Name + " could not be reached, and keeps its side until it is revoked there"
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.unpair", Target: p.Name, Result: store.ResultOK,
		Detail: detail, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "No longer paired with " + p.Name, Detail: "by " + who})
	s.fleetChanged()
	s.throughKick()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "told": told})
}

// handleFleetLook is POST /api/fleet/look: ask the network now.
func (s *Server) handleFleetLook(w http.ResponseWriter, r *http.Request) {
	if f := s.fleetReady(); f != nil {
		f.mdns.Query()
		go s.readPeers(context.WithoutCancel(r.Context()), f, true)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* certificateRow is the web certificate as the Panels page shows it
 * (1.130.1; decision 173): its SHA-256 in full, and the first 16 digits
 * in fours -- the form the app shows when it meets the panel the first
 * time, to be compared by eye. nil when the panel serves no TLS. */
func certificateRow(fp string) map[string]any {
	if fp == "" {
		return nil
	}
	hexOnly := strings.ReplaceAll(fp, ":", "")
	return map[string]any{"sha256": fp, "short": fleet.Short(hexOnly)}
}
