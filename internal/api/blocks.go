package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* A device kept from a far end (1.157.0; design/appliances.md, decisions
 * 266 and 269-270): "Block it for <device>" in a connection's drawer on the
 * Network page, until somebody lets it through -- there, or on the
 * Firewall page, where every block is listed. The broker keeps the list
 * and the router drops what the device sends to the far end's addresses;
 * this tier decides who may (net.write, as naming a far end), and, for a
 * far end known by name, tells the broker each address the house is given
 * for it (learnBlocks), so a service that moves between addresses stays
 * blocked. */

/* brokerProblem is what a refused call says to a person: a bad argument's
 * message alone. Until 1.157.0 the callers trimmed "bad_args: ", which the
 * broker never says -- its code is EBADARGS -- so the page read
 * "EBADARGS: key: ...". */
func brokerProblem(err error) string {
	var pe *proto.Error
	if errors.As(err, &pe) && pe.Code == proto.CodeBadArgs {
		return pe.Message
	}
	return err.Error()
}

// blockAddrsMost is how many addresses one learn may carry: the broker's BlockAddrsMax.
const blockAddrsMost = 64

// blockEntry is one block as the broker keeps it.
type blockEntry struct {
	MAC   string   `json:"mac"`
	Key   string   `json:"key"`
	Addrs []string `json:"addrs"`
	At    string   `json:"at"`
	By    string   `json:"by"`
}

type blockState struct {
	Available bool         `json:"available"`
	Blocked   []blockEntry `json:"blocked"`
}

func (s *Server) blocks(ctx context.Context) (blockState, bool) {
	var st blockState
	if s.cfg.Broker == nil {
		return st, false
	}
	if err := s.cfg.Broker.Call(ctx, "core.block.state", map[string]any{}, proto.Actor{User: "-"}, &st); err != nil {
		return blockState{}, false
	}
	return st, true
}

// blockSet is the blocks in force, by device and far end, for the connections.
func (st blockState) set() map[string]bool {
	out := map[string]bool{}
	for _, b := range st.Blocked {
		out[b.MAC+" "+b.Key] = true
	}
	return out
}

/* learnBlocks tells the broker the addresses the house was given for each
 * far end blocked by name -- only, when only is not "", that one. The net
 * module hears them (GET /names); the broker adds the new ones and renders
 * the firewall again only for those. */
func (s *Server) learnBlocks(ctx context.Context, only string) {
	st, ok := s.blocks(ctx)
	if !ok {
		return
	}
	q := url.Values{}
	seen := map[string]bool{}
	for _, b := range st.Blocked {
		if !strings.HasPrefix(b.Key, "name:") || seen[b.Key] || (only != "" && b.Key != only) {
			continue
		}
		seen[b.Key] = true
		q.Add("name", strings.TrimPrefix(b.Key, "name:"))
	}
	if len(seen) == 0 {
		return
	}
	var got struct {
		Names map[string][]string `json:"names"`
	}
	if err := s.moduleGetAs(ctx, "net", "/names?"+q.Encode(), "net.access", &got); err != nil {
		return
	}
	names := make([]string, 0, len(got.Names))
	for n := range got.Names {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		addrs := got.Names[n]
		if len(addrs) == 0 || !seen["name:"+n] {
			continue
		}
		if len(addrs) > blockAddrsMost {
			addrs = addrs[len(addrs)-blockAddrsMost:]
		}
		var reply map[string]any
		if err := s.cfg.Broker.Call(ctx, "core.block.learn", map[string]any{"key": "name:" + n, "addrs": addrs}, proto.Actor{User: "-"}, &reply); err != nil {
			s.cfg.Logger.Printf("blocks: the addresses of %s: %v", n, err)
		}
	}
}

// blockView is one block as the Firewall page lists it.
type blockView struct {
	MAC    string `json:"mac"`
	Device string `json:"device"`
	Person string `json:"person,omitempty"`
	Key    string `json:"key"`
	What   string `json:"what"`
	Given  string `json:"given,omitempty"`
	Addrs  int    `json:"addrs"`
	At     string `json:"at"`
	By     string `json:"by"`
}

// handleBlocks is GET /api/connections/blocks: every block, for the Firewall page.
func (s *Server) handleBlocks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, ok := s.blocks(ctx)
	if !ok {
		httpx.JSON(w, http.StatusOK, map[string]any{"available": false, "blocked": []blockView{}})
		return
	}
	labels := s.deviceLabels(ctx)
	whose := s.deviceWhose(ctx)
	given, _ := s.cfg.Store.FarNames(ctx)
	out := make([]blockView, 0, len(st.Blocked))
	for _, b := range st.Blocked {
		v := blockView{MAC: b.MAC, Device: labels[b.MAC], Person: whose[b.MAC], Key: b.Key, Addrs: len(b.Addrs), At: b.At, By: b.By}
		_, v.What, _ = strings.Cut(b.Key, ":")
		if v.Device == "" {
			v.Device = b.MAC
		}
		if g, ok := given[b.Key]; ok {
			v.Given = g.Name
		}
		out = append(out, v)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"available": st.Available, "blocked": out})
}

// deviceWhose is whose each device is, by hardware address.
func (s *Server) deviceWhose(ctx context.Context) map[string]string {
	whose := map[string]string{}
	people, err := s.cfg.Store.People(ctx)
	if err != nil {
		return whose
	}
	byID := map[int64]string{}
	for _, p := range people {
		byID[p.ID] = p.Name
	}
	if owners, err := s.cfg.Store.DeviceOwners(ctx); err == nil {
		for mac, id := range owners {
			whose[strings.ToLower(mac)] = byID[id]
		}
	}
	return whose
}

type blockReq struct {
	MAC  string `json:"mac"`
	Key  string `json:"key"`
	Addr string `json:"addr,omitempty"`
	// Undo lets it through.
	Undo bool `json:"undo,omitempty"`
}

// handleBlock is POST /api/connections/block: block, or let through.
func (s *Server) handleBlock(w http.ResponseWriter, r *http.Request) {
	var req blockReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	mac, key := strings.ToLower(strings.TrimSpace(req.MAC)), strings.ToLower(strings.TrimSpace(req.Key))
	_, what, _ := strings.Cut(key, ":")
	label := s.deviceLabels(ctx)[mac]
	if label == "" {
		label = mac
	}
	verb, args, action := "core.block.set", map[string]any{"mac": mac, "key": key, "addr": req.Addr}, "core.connections.block"
	sentence := "Blocked " + what + " for " + label
	if req.Undo {
		verb, args, action = "core.block.clear", map[string]any{"mac": mac, "key": key}, "core.connections.unblock"
		sentence = "Let " + label + " through to " + what + " again"
	}
	u := httpx.User(ctx)
	e := store.AuditEntry{Action: action, Target: mac, Detail: key, Result: store.ResultOK, RemoteAddr: s.clientIP(r),
		RequestID: httpx.RequestID(ctx)}
	if u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	problem := ""
	var got map[string]any
	if s.cfg.Broker == nil {
		problem = "the broker is not answering"
	} else if err := s.cfg.Broker.Call(ctx, verb, args, s.actorOf(r), &got); err != nil {
		problem = brokerProblem(err)
	} else if p, _ := got["problem"].(string); p != "" {
		problem = p
	}
	if problem != "" {
		e.Result, e.Detail = store.ResultError, key+": "+problem
		s.audit(ctx, e)
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": problem})
		return
	}
	s.audit(ctx, e)
	if req.Undo && got["was_blocked"] == false {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "change", Level: "good",
		Text: sentence, Detail: "by " + whoName(u), Link: "m/net"})
	if !req.Undo && strings.HasPrefix(key, "name:") {
		// The name's other addresses at once, not at the next tick.
		s.learnBlocks(ctx, key)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
