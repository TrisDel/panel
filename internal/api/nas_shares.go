package api

import (
	"context"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/fleet"
)

/* The NAS module's shares (1.116.0; design/appliances.md, decisions
 * 100-106): signed in to with the panel accounts' own names and
 * passwords. Samba needs each one's NT hash, which only this process has
 * (the store), so it sends the broker the accounts -- every account, for
 * the page's list, and the hash of each enabled one that has it -- when an
 * account changes and every half minute. The broker answers how many
 * shares there are; while there is one, the shares are announced by this
 * panel's own mDNS, for the macOS Finder (decision 104). */

const sharesEvery = 30 * time.Second

func (s *Server) sharesKickC() chan struct{} {
	s.sharesOnce.Do(func() { s.sharesC = make(chan struct{}, 1) })
	return s.sharesC
}

func (s *Server) sharesKick() {
	select {
	case s.sharesKickC() <- struct{}{}:
	default:
	}
}

func (s *Server) sharesLoop(ctx context.Context, f *fleetState) {
	t := time.NewTicker(sharesEvery)
	defer t.Stop()
	for {
		s.pushShareLogins(ctx, f)
		select {
		case <-ctx.Done():
			return
		case <-s.sharesKickC():
			select { // a change made of several writes goes as one
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		case <-t.C:
		}
	}
}

// smbServices are what announces the shares: SMB, and the icon Finder shows.
func smbServices(name string) []fleet.Service {
	return []fleet.Service{
		{Type: "_smb._tcp.local.", Instance: name, Port: 445},
		{Type: "_device-info._tcp.local.", Instance: name, Port: 0, TXT: map[string]string{"model": "MacSamba"}},
	}
}

/* pushShareLogins sends the accounts to the broker, and announces the
 * shares or stops. With NAS off, or a broker too old to know shares,
 * nothing is announced. */
func (s *Server) pushShareLogins(ctx context.Context, f *fleetState) {
	if s.cfg.Broker == nil {
		return
	}
	/* Only while NAS is on (review, 1.116.0): the broker refuses a
	 * module's verb while it is off, and every refusal is written to the
	 * audit log -- once each half minute, on every panel without NAS. */
	if m, ok := s.cfg.Modules.Get("nas"); !ok || !m.Enabled {
		if f != nil && f.mdns != nil {
			f.mdns.SetServices(nil)
		}
		return
	}
	users, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return
	}
	logins, err := s.cfg.Store.ShareLogins(ctx)
	if err != nil {
		return
	}
	hash := map[string]string{}
	for _, l := range logins {
		hash[l.Username] = l.NTHash
	}
	type account struct {
		Username string `json:"username"`
		NTHash   string `json:"nt_hash"`
		Disabled bool   `json:"disabled,omitempty"` // for the page: why it cannot sign in
		// A share-only account (1.119.0): it opens shares and nothing else.
		ShareOnly bool `json:"share_only,omitempty"`
	}
	accts := []account{}
	panel := map[string]bool{}
	for _, u := range users {
		panel[u.Username] = true
		accts = append(accts, account{Username: u.Username, NTHash: hash[u.Username], Disabled: u.Disabled})
	}
	/* And the share-only accounts. A panel account given the same name
	 * since -- replicated from a paired panel, where nothing could refuse
	 * it -- is the one Samba knows; the page says so beside the other. */
	if only, err := s.cfg.Store.ShareAccountLogins(ctx); err == nil {
		for _, l := range only {
			if !panel[l.Username] {
				accts = append(accts, account{Username: l.Username, NTHash: l.NTHash, ShareOnly: true})
			}
		}
	}
	var out struct {
		Shares int `json:"shares"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = s.cfg.Broker.Call(cctx, "nas.logins", map[string]any{"accounts": accts},
		proto.Actor{User: "panel", RemoteAddr: "local"}, &out)
	if f == nil || f.mdns == nil {
		return
	}
	if err != nil || out.Shares == 0 {
		f.mdns.SetServices(nil)
		return
	}
	f.mdns.SetServices(smbServices(f.name))
}
