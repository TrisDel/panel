package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* Blocked far ends (1.157.0; design/appliances.md, decisions 266 and
 * 269-270).
 *
 * From the Network page's connections: one device kept from one far end,
 * until somebody lets it through. The far end is known by the name the
 * device looked up (www.youtube.com) when there was one, else by its
 * address -- as the page keeps a name given to it (api.farKey). A name
 * stands for every address the house's devices are given for it while the
 * block stands: the web tier hears them from the net module and adds them
 * here (core.block.learn), each a drop of its own in the router's forward
 * chain (nftconf.WithBlocked, in withLocal).
 *
 * Kept in the firewall's state directory, blocked.json, beside the paused
 * devices; only on a router, as they are. */

const blockedFile = "blocked.json"

const (
	// BlockAddrsMax is how many addresses one block keeps, the newest.
	BlockAddrsMax = 64
	// BlocksMax is how many blocks there may be.
	BlocksMax = 256
)

// blockLabelRE is one label of a name: what DNS answers carry, underscores included.
var blockLabelRE = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)

// farEndName says a far end's name is one: two labels or more.
func farEndName(v string) bool {
	v = strings.TrimSuffix(v, ".")
	labels := strings.Split(v, ".")
	if len(v) > 253 || len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !blockLabelRE.MatchString(l) {
			return false
		}
	}
	return true
}

// Block is one device kept from one far end.
type Block struct {
	MAC string `json:"mac"`
	// Key is "name:" and the name, or "addr:" and the address.
	Key   string    `json:"key"`
	Addrs []string  `json:"addrs"`
	At    time.Time `json:"at"`
	By    string    `json:"by"`
}

// What is the far end, as a person would say it.
func (b Block) What() string {
	_, v, _ := strings.Cut(b.Key, ":")
	return v
}

// BlocksConfig is what the list needs.
type BlocksConfig struct {
	Path string
	// Available says the machine routes devices' traffic.
	Available func() bool
	// Changed renders the firewall again.
	Changed func(ctx context.Context, what, by string)
	Now     func() time.Time
}

// Blocks is the list.
type Blocks struct {
	cfg BlocksConfig
	mu  sync.Mutex
}

// NewBlocks makes it.
func NewBlocks(cfg BlocksConfig) *Blocks {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Blocks{cfg: cfg}
}

/* blockKey checks a far end's key, and gives the address that goes with
 * an "addr:" one. */
func blockKey(key string) (netip.Addr, bool) {
	kind, v, ok := strings.Cut(key, ":")
	if !ok {
		return netip.Addr{}, false
	}
	switch kind {
	case "name":
		return netip.Addr{}, farEndName(v)
	case "addr":
		a, err := netip.ParseAddr(v)
		if err != nil || a.Zone() != "" || a.Unmap().String() != v {
			return netip.Addr{}, false
		}
		return a, true
	}
	return netip.Addr{}, false
}

func (p *Blocks) load() []Block {
	var list, out []Block
	b, err := os.ReadFile(p.cfg.Path)
	if err != nil || json.Unmarshal(b, &list) != nil {
		return nil
	}
	for _, e := range list {
		if _, ok := blockKey(e.Key); ok && pauseMACRE.MatchString(e.MAC) {
			out = append(out, e)
		}
	}
	return out
}

func (p *Blocks) save(list []Block) error {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].MAC != list[j].MAC {
			return list[i].MAC < list[j].MAC
		}
		return list[i].Key < list[j].Key
	})
	if list == nil {
		list = []Block{}
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	return installFile(p.cfg.Path, b, 0o640)
}

// List is every block.
func (p *Blocks) List() []Block {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.load()
}

// Rules is the blocks as the firewall takes them.
func (p *Blocks) Rules() []nftconf.Blocked {
	var out []nftconf.Blocked
	for _, b := range p.List() {
		out = append(out, nftconf.Blocked{MAC: b.MAC, What: b.What(), Addrs: b.Addrs})
	}
	return out
}

/* addAddrs puts addrs at the end of have, each once, keeping the newest
 * BlockAddrsMax; says how many were new. */
func addAddrs(have []string, addrs []string) ([]string, int) {
	n := 0
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil || ip.Zone() != "" {
			continue
		}
		s := ip.Unmap().String()
		at := -1
		for i, h := range have {
			if h == s {
				at = i
				break
			}
		}
		if at >= 0 {
			// Seen again: to the end, the newest.
			have = append(append(have[:at:at], have[at+1:]...), s)
			continue
		}
		have = append(have, s)
		n++
	}
	if len(have) > BlockAddrsMax {
		have = have[len(have)-BlockAddrsMax:]
	}
	return have, n
}

// Set blocks a device from a far end, starting with addr.
func (p *Blocks) Set(ctx context.Context, mac, key, addr, by string) (Block, string) {
	mac, key = strings.ToLower(mac), strings.ToLower(key)
	if !pauseMACRE.MatchString(mac) {
		return Block{}, "that is not a device's hardware address"
	}
	ka, ok := blockKey(key)
	if !ok {
		return Block{}, "that is not a far end: a name or an address"
	}
	a, err := netip.ParseAddr(addr)
	if err != nil || a.Zone() != "" {
		return Block{}, "that is not an address"
	}
	if ka.IsValid() && ka != a.Unmap() {
		return Block{}, "the address is not the far end's"
	}
	if p.cfg.Available != nil && !p.cfg.Available() {
		return Block{}, "only a router can block a device's connections: this machine routes nobody's traffic"
	}
	p.mu.Lock()
	list := p.load()
	at := -1
	for i, e := range list {
		if e.MAC == mac && e.Key == key {
			at = i
		}
	}
	var e Block
	if at >= 0 {
		list[at].Addrs, _ = addAddrs(list[at].Addrs, []string{addr})
		e = list[at]
	} else {
		if len(list) >= BlocksMax {
			p.mu.Unlock()
			return Block{}, "there are as many blocks as there may be: let one through first"
		}
		e = Block{MAC: mac, Key: key, At: p.cfg.Now().UTC(), By: by}
		e.Addrs, _ = addAddrs(nil, []string{addr})
		list = append(list, e)
	}
	err = p.save(list)
	p.mu.Unlock()
	if err != nil {
		return Block{}, "the block could not be recorded: " + err.Error()
	}
	p.changed(ctx, mac+" blocked from "+blockWords(key), by)
	return e, ""
}

// Clear lets a device through to a far end again; says whether it was blocked.
func (p *Blocks) Clear(ctx context.Context, mac, key, by string) (bool, string) {
	mac, key = strings.ToLower(mac), strings.ToLower(key)
	if !pauseMACRE.MatchString(mac) {
		return false, "that is not a device's hardware address"
	}
	p.mu.Lock()
	list := p.load()
	var keep []Block
	for _, e := range list {
		if e.MAC != mac || e.Key != key {
			keep = append(keep, e)
		}
	}
	was := len(keep) != len(list)
	err := p.save(keep)
	p.mu.Unlock()
	if err != nil {
		return was, "the block could not be taken off: " + err.Error()
	}
	if was {
		p.changed(ctx, mac+" let through to "+blockWords(key)+" again", by)
	}
	return was, ""
}

/* Learn adds the addresses a name was given to every block of that name;
 * says how many were new. The firewall is rendered again only for a new one. */
func (p *Blocks) Learn(ctx context.Context, key string, addrs []string) (int, string) {
	key = strings.ToLower(key)
	if !strings.HasPrefix(key, "name:") {
		return 0, "only a far end known by name is given new addresses"
	}
	if _, ok := blockKey(key); !ok {
		return 0, "that is not a far end: a name or an address"
	}
	p.mu.Lock()
	list := p.load()
	total := 0
	for i := range list {
		if list[i].Key != key {
			continue
		}
		var n int
		list[i].Addrs, n = addAddrs(list[i].Addrs, addrs)
		total += n
	}
	var err error
	if total > 0 {
		err = p.save(list)
	}
	p.mu.Unlock()
	if err != nil {
		return 0, "the addresses could not be recorded: " + err.Error()
	}
	if total > 0 {
		what := " new address"
		if total > 1 {
			what = " new addresses"
		}
		p.changed(ctx, blockWords(key)+", which is blocked for a device, has "+strconv.Itoa(total)+what, "")
	}
	return total, ""
}

func (p *Blocks) changed(ctx context.Context, what, by string) {
	if p.cfg.Changed != nil {
		p.cfg.Changed(ctx, what, by)
	}
}

// blockWords is a block's far end in words: "youtube.com", "203.0.113.7".
func blockWords(key string) string {
	if i := strings.IndexByte(key, ':'); i >= 0 && (key[:i] == "name" || key[:i] == "addr") {
		return key[i+1:]
	}
	return key
}

/* RegisterBlockVerbs adds core.block.state, .set, .clear and .learn: the
 * web tier's alone (CoreOnly), which decides who may. */
func RegisterBlockVerbs(reg *Registry, p *Blocks) {
	reg.Add(&Verb{
		Name: "core.block.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "The devices kept from a far end, and whether this machine can keep one.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			avail := p.cfg.Available == nil || p.cfg.Available()
			list := p.List()
			if list == nil {
				list = []Block{}
			}
			return map[string]any{"available": avail, "blocked": list}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.block.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Keep a device from a far end, until it is let through.",
		Validate: func(args json.RawMessage) error {
			_, err := blockArgs(args, true)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := blockArgs(args, true)
			return "blocked " + a.Key + " for " + a.MAC
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := blockArgs(req.Args, true)
			if err != nil {
				return nil, err
			}
			e, problem := p.Set(ctx, a.MAC, a.Key, a.Addr, req.Actor.User)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "block": e}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.block.clear", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Let a device through to a far end again.",
		Validate: func(args json.RawMessage) error {
			_, err := blockArgs(args, false)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := blockArgs(args, false)
			return "let " + a.MAC + " through to " + a.Key
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := blockArgs(req.Args, false)
			if err != nil {
				return nil, err
			}
			was, problem := p.Clear(ctx, a.MAC, a.Key, req.Actor.User)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "was_blocked": was}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.block.learn", Module: "core", CoreOnly: true, Mutates: true, HighVolume: true,
		Summary: "Add the addresses a blocked name was given.",
		Validate: func(args json.RawMessage) error {
			_, _, err := learnArgs(args)
			return err
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			key, addrs, err := learnArgs(req.Args)
			if err != nil {
				return nil, err
			}
			n, problem := p.Learn(ctx, key, addrs)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "added": n}, nil
		},
	})
}

type blockArg struct {
	MAC  string `json:"mac"`
	Key  string `json:"key"`
	Addr string `json:"addr"`
}

func blockArgs(args json.RawMessage, withAddr bool) (blockArg, error) {
	var a blockArg
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return a, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	a.MAC, a.Key = strings.ToLower(a.MAC), strings.ToLower(a.Key)
	if !pauseMACRE.MatchString(a.MAC) {
		return a, proto.Errorf(proto.CodeBadArgs, "mac: not a hardware address")
	}
	if _, ok := blockKey(a.Key); !ok {
		return a, proto.Errorf(proto.CodeBadArgs, "key: not a far end")
	}
	if withAddr {
		if ip, err := netip.ParseAddr(a.Addr); err != nil || ip.Zone() != "" {
			return a, proto.Errorf(proto.CodeBadArgs, "addr: not an address")
		}
	} else if a.Addr != "" {
		return a, proto.Errorf(proto.CodeBadArgs, "addr: not wanted")
	}
	return a, nil
}

func learnArgs(args json.RawMessage) (string, []string, error) {
	var a struct {
		Key   string   `json:"key"`
		Addrs []string `json:"addrs"`
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return "", nil, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	a.Key = strings.ToLower(a.Key)
	if _, ok := blockKey(a.Key); !ok || !strings.HasPrefix(a.Key, "name:") {
		return "", nil, proto.Errorf(proto.CodeBadArgs, "key: not a far end known by name")
	}
	if len(a.Addrs) == 0 || len(a.Addrs) > BlockAddrsMax {
		return "", nil, proto.Errorf(proto.CodeBadArgs, "addrs: 1 to %d addresses", BlockAddrsMax)
	}
	for _, s := range a.Addrs {
		if ip, err := netip.ParseAddr(s); err != nil || ip.Zone() != "" {
			return "", nil, proto.Errorf(proto.CodeBadArgs, "addrs: not an address: %q", s)
		}
	}
	return a.Key, a.Addrs, nil
}
