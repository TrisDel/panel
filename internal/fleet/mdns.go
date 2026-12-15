package fleet

import (
	"context"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

/* mDNS, the panel's own (decision 32): it announces this panel as
 * _panel._tcp on the local network, answers others asking, and listens
 * for the rest. No avahi. Discovery is not trust: a panel found is a panel
 * listed as not paired, nothing more.
 *
 * On the networks this machine is part of, never on the internet side: a
 * router's uplink is not announced on and not listened to (Allow).
 *
 * The record times are RFC 6762's: two minutes for what names a host (SRV,
 * A), 75 minutes for the rest. A panel that goes says goodbye (time zero);
 * one that is switched off is dropped two minutes after it was last heard,
 * and the Panels page asks again while it is open.
 */

// Group is where mDNS is spoken.
var Group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

const (
	hostTTL  = 120
	otherTTL = 4500
)

// Announce is what this panel says about itself.
type Announce struct {
	Instance string // unique on the network: "nas-3F9A"
	Port     int
	TXT      map[string]string
}

/* Service is another service this machine offers, announced beside the
 * panel on the same interfaces (1.116.0): the NAS module's SMB shares,
 * for the macOS Finder's sidebar (decision 104). */
type Service struct {
	Type     string // "_smb._tcp.local."
	Instance string // what it is listed as: the machine's name
	Port     int
	TXT      map[string]string
}

func (s Service) fqdn() string { return strings.ToLower(s.Instance) + "." + s.Type }

// Found is another panel heard on the network.
type Found struct {
	Instance    string    `json:"instance"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	Version     string    `json:"version"`
	Modules     []string  `json:"modules"`
	Addr        string    `json:"address"` // ip:port
	Iface       string    `json:"interface"`
	Heard       time.Time `json:"heard"`
	ttl         time.Duration
}

/* maxFound is how many panels are remembered. A network has a handful; a
 * device on it announcing thousands of made-up ones is not remembered past
 * this. */
const maxFound = 64

// MDNS is the announcer and the listener.
type MDNS struct {
	mu      sync.Mutex
	self    Announce
	extra   []Service
	found   map[string]*Found
	replied map[string]time.Time // where an answer went, and when
	onLink  func(*net.Interface, net.IP) bool
	allow   func(net.Interface) bool
	change  func()
	group   *net.UDPAddr
	sock    socket
	now     func() time.Time
}

// socket is the network side, so the rest can be tried without one.
type socket interface {
	// send writes to dst, out of the interface when dst is multicast.
	send(b []byte, dst *net.UDPAddr, ifindex int) error
	// joined is the interfaces spoken on now.
	joined() []net.Interface
}

// NewMDNS makes one; Run starts it. change is told when what is found
// changes.
func NewMDNS(self Announce, allow func(net.Interface) bool, change func()) *MDNS {
	if allow == nil {
		allow = func(net.Interface) bool { return true }
	}
	if change == nil {
		change = func() {}
	}
	return &MDNS{self: self, found: map[string]*Found{}, allow: allow, change: change,
		group: Group, now: time.Now, onLink: onLink}
}

func (m *MDNS) instanceFQDN() string {
	return strings.ToLower(m.self.Instance) + "." + ServiceType
}

func (m *MDNS) hostFQDN() string {
	return strings.ToLower(m.self.Instance) + ".local."
}

/* records is this panel's answer on one interface: PTR, SRV, TXT and the
 * interface's IPv4 addresses. ttl zero is the goodbye. */
func (m *MDNS) records(iface *net.Interface, goodbye bool) []record {
	m.mu.Lock()
	self, extra := m.self, m.extra
	m.mu.Unlock()
	t := func(v uint32) uint32 {
		if goodbye {
			return 0
		}
		return v
	}
	inst, host := m.instanceFQDN(), m.hostFQDN()
	rs := []record{
		{name: ServiceType, rtype: typePTR, ttl: t(otherTTL), target: inst},
		{name: inst, rtype: typeSRV, flush: true, ttl: t(hostTTL), port: uint16(self.Port), target: host},
		{name: inst, rtype: typeTXT, flush: true, ttl: t(otherTTL), txt: self.TXT},
	}
	rs = append(rs, serviceRecords(extra, host, t)...)
	if iface != nil {
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				rs = append(rs, record{name: host, rtype: typeA, flush: true, ttl: t(hostTTL), ip: n.IP.To4()})
			}
		}
	}
	return rs
}

func serviceRecords(ss []Service, host string, t func(uint32) uint32) []record {
	var rs []record
	for _, s := range ss {
		txt := s.TXT
		if txt == nil {
			txt = map[string]string{}
		}
		rs = append(rs,
			record{name: s.Type, rtype: typePTR, ttl: t(otherTTL), target: s.fqdn()},
			record{name: s.fqdn(), rtype: typeSRV, flush: true, ttl: t(hostTTL), port: uint16(s.Port), target: host},
			record{name: s.fqdn(), rtype: typeTXT, flush: true, ttl: t(otherTTL), txt: txt})
	}
	return rs
}

/* SetServices changes the other services announced: those added are
 * said on the network, and those gone said goodbye to (time zero), so a
 * Mac drops a share server that is no longer there at once. */
func (m *MDNS) SetServices(ss []Service) {
	m.mu.Lock()
	var gone []Service
	for _, o := range m.extra {
		kept := false
		for _, n := range ss {
			kept = kept || (n.fqdn() == o.fqdn() && n.Port == o.Port)
		}
		if !kept {
			gone = append(gone, o)
		}
	}
	same := len(gone) == 0 && len(ss) == len(m.extra)
	m.extra = append([]Service{}, ss...)
	m.mu.Unlock()
	if same {
		return
	}
	if sock := m.socket(); sock != nil && len(gone) > 0 {
		for _, ifc := range sock.joined() {
			msg := &message{response: true, answers: serviceRecords(gone, m.hostFQDN(), func(uint32) uint32 { return 0 })}
			sock.send(msg.pack(), m.group, ifc.Index)
		}
	}
	m.announce(false)
}

// Services are the other services announced now.
func (m *MDNS) Services() []Service {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Service{}, m.extra...)
}

// SetTXT changes what is announced, and says so on the network if it
// changed.
func (m *MDNS) SetTXT(txt map[string]string) {
	m.mu.Lock()
	same := len(txt) == len(m.self.TXT)
	for k, v := range txt {
		if m.self.TXT[k] != v {
			same = false
		}
	}
	m.self.TXT = txt
	m.mu.Unlock()
	if !same {
		m.announce(false)
	}
}

func (m *MDNS) socket() socket {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sock
}

func (m *MDNS) announce(goodbye bool) {
	sock := m.socket()
	if sock == nil {
		return
	}
	for _, ifc := range sock.joined() {
		ifc := ifc
		msg := &message{response: true, answers: m.records(&ifc, goodbye)}
		sock.send(msg.pack(), m.group, ifc.Index)
	}
}

/* Rejoin looks at the interfaces again now -- the uplink or the ports
 * changed -- rather than at the next half-minute look, and announces this
 * panel on any it now speaks on. */
func (m *MDNS) Rejoin() {
	if r, ok := m.socket().(interface{ rejoin(*MDNS) bool }); ok && r.rejoin(m) {
		m.announce(false)
	}
}

// Query asks the network who is there.
func (m *MDNS) Query() {
	sock := m.socket()
	if sock == nil {
		return
	}
	msg := &message{questions: []question{{name: ServiceType, qtype: typePTR}}}
	b := msg.pack()
	for _, ifc := range sock.joined() {
		sock.send(b, m.group, ifc.Index)
	}
}

// Found is the panels heard lately, by name.
func (m *MDNS) Found() []Found {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var out []Found
	for k, f := range m.found {
		if now.Sub(f.Heard) > f.ttl {
			delete(m.found, k)
			continue
		}
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Instance < out[j].Instance
	})
	return out
}

/* handle is one packet: a question to answer, or an answer to note. from
 * is who sent it; ifc the interface it came in on. */
func (m *MDNS) handle(b []byte, from *net.UDPAddr, ifc *net.Interface) {
	if ifc == nil || !m.allow(*ifc) {
		return
	}
	msg, err := unpack(b)
	if err != nil {
		return
	}
	if !msg.response {
		m.answer(msg, from, ifc)
		return
	}
	m.note(msg, from, ifc)
}

func (m *MDNS) answer(q *message, from *net.UDPAddr, ifc *net.Interface) {
	inst, host := m.instanceFQDN(), m.hostFQDN()
	all := m.records(ifc, false)
	m.mu.Lock()
	extra := m.extra
	m.mu.Unlock()
	var asked []question
	unicast := false
	for _, qq := range q.questions {
		want := func(name string, types ...uint16) bool {
			if qq.name != name {
				return false
			}
			for _, t := range types {
				if qq.qtype == t || qq.qtype == typeANY {
					return true
				}
			}
			return false
		}
		ours := want(ServiceType, typePTR) || want(inst, typeSRV, typeTXT) || want(host, typeA)
		for _, s := range extra {
			ours = ours || want(s.Type, typePTR) || want(s.fqdn(), typeSRV, typeTXT)
		}
		if ours {
			asked = append(asked, qq)
			if qq.qu {
				unicast = true
			}
		}
	}
	if len(asked) == 0 {
		return
	}
	/* An answer by unicast goes only to somebody on this interface's own
	 * network (RFC 6762, 11): a question with a forged source must not
	 * make this panel send its answer at a stranger on the internet. */
	direct := from.Port != m.group.Port || unicast
	if direct && !m.onLink(ifc, from.IP) {
		return
	}
	/* And not more than once a second to one place: the answer is larger
	 * than the question. */
	key := ifc.Name + "|" + m.group.String()
	if direct {
		key = from.IP.String()
	}
	if !m.mayReply(key) {
		return
	}
	reply := &message{response: true, answers: all}
	dst := m.group
	// A question from a port other than 5353 is a one-shot resolver's: the
	// answer goes to it, with its question and its id (RFC 6762, 6.7).
	if from.Port != m.group.Port {
		reply.id, reply.questions = q.id, asked
		for i := range reply.answers {
			if reply.answers[i].ttl > 10 {
				reply.answers[i].ttl = 10
			}
		}
		dst = from
	} else if unicast {
		dst = from
	}
	if sock := m.socket(); sock != nil {
		sock.send(reply.pack(), dst, ifc.Index)
	}
}

func (m *MDNS) note(r *message, from *net.UDPAddr, ifc *net.Interface) {
	type inst struct {
		ptr  bool
		gone bool
		srv  *record
		txt  map[string]string
		ttl  uint32
	}
	byName := map[string]*inst{}
	get := func(n string) *inst {
		if byName[n] == nil {
			byName[n] = &inst{}
		}
		return byName[n]
	}
	for i := range r.answers {
		a := &r.answers[i]
		switch a.rtype {
		case typePTR:
			if a.name == ServiceType {
				in := get(a.target)
				in.ptr = true
				in.gone = a.ttl == 0
			}
		case typeSRV:
			if strings.HasSuffix(a.name, "."+ServiceType) {
				in := get(a.name)
				in.srv = a
				in.ttl = a.ttl
				if a.ttl == 0 {
					in.gone = true
				}
			}
		case typeTXT:
			if strings.HasSuffix(a.name, "."+ServiceType) {
				get(a.name).txt = a.txt
			}
		}
	}
	m.mu.Lock()
	ownFP := m.self.TXT["fp"]
	changed := false
	now := m.now()
	for name, in := range byName {
		if name == m.instanceFQDN() {
			continue
		}
		if in.gone {
			if _, ok := m.found[name]; ok {
				delete(m.found, name)
				changed = true
			}
			continue
		}
		// A fingerprint is a SHA-256 in hex; anything else is no panel.
		if in.srv == nil || in.txt == nil || !isFingerprint(in.txt["fp"]) || in.txt["fp"] == ownFP {
			continue
		}
		/* Two minutes at most, as a panel's own records say: a record
		 * claiming to last a century would be remembered for one. */
		ttl := in.ttl
		if ttl > hostTTL {
			ttl = hostTTL
		}
		f := &Found{
			Instance: strings.TrimSuffix(name, "."+ServiceType), Name: in.txt["name"],
			Fingerprint: in.txt["fp"], Version: short(in.txt["ver"], 32),
			Addr:  net.JoinHostPort(from.IP.String(), itoa(int(in.srv.port))),
			Iface: ifc.Name, Heard: now, ttl: time.Duration(ttl) * time.Second,
		}
		f.Name = short(f.Name, 63)
		if mods := in.txt["mods"]; mods != "" {
			for i, id := range strings.Split(mods, ",") {
				if i >= 32 {
					break
				}
				f.Modules = append(f.Modules, short(id, 32))
			}
		}
		old := m.found[name]
		if old == nil && len(m.found) >= maxFound {
			m.expireLocked(now)
			if len(m.found) >= maxFound {
				continue
			}
		}
		if old == nil || old.Addr != f.Addr || old.Version != f.Version || old.Name != f.Name ||
			strings.Join(old.Modules, ",") != strings.Join(f.Modules, ",") {
			changed = true
		}
		m.found[name] = f
	}
	m.mu.Unlock()
	if changed {
		m.change()
	}
}

func (m *MDNS) expireLocked(now time.Time) {
	for k, f := range m.found {
		if now.Sub(f.Heard) > f.ttl {
			delete(m.found, k)
		}
	}
}

// mayReply says whether an answer may go to key now: once a second.
func (m *MDNS) mayReply(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.replied == nil || len(m.replied) > 1024 {
		m.replied = map[string]time.Time{}
	}
	if at, ok := m.replied[key]; ok && now.Sub(at) < time.Second {
		return false
	}
	m.replied[key] = now
	return true
}

// onLink says whether ip is on one of the interface's own networks.
func onLink(ifc *net.Interface, ip net.IP) bool {
	addrs, err := ifc.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.Contains(ip) {
			return true
		}
	}
	return false
}

func isFingerprint(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func short(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// Run speaks mDNS until ctx ends, and says goodbye.
func (m *MDNS) Run(ctx context.Context) error {
	s, err := listen(ctx, m)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sock = s
	m.mu.Unlock()
	defer func() {
		m.announce(true)
		m.mu.Lock()
		m.sock = nil
		m.mu.Unlock()
		s.close()
	}()
	m.announce(false)
	m.Query()
	// Twice, a second apart (RFC 6762, 8.3): one packet may be lost.
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		m.announce(false)
	}
	<-ctx.Done()
	return nil
}
