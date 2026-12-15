package modreg

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"panel/internal/events"
)

// Registry holds the loaded modules and their reverse proxies.
type Registry struct {
	mu      sync.RWMutex
	mods    map[string]*Module
	proxies map[string]*httputil.ReverseProxy
	order   []string
	hub     *events.Hub
	logger  *log.Logger
}

func New(hub *events.Hub, logger *log.Logger) *Registry {
	if logger == nil {
		logger = log.Default()
	}
	return &Registry{
		mods:    map[string]*Module{},
		proxies: map[string]*httputil.ReverseProxy{},
		hub:     hub,
		logger:  logger,
	}
}

// Load discovers modules under root and registers their channels.
func (r *Registry) Load(root string) []error {
	mods, probs := Discover(root)

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, m := range mods {
		if _, dup := r.mods[m.ID]; dup {
			continue
		}
		bad := false
		for _, c := range m.Channels {
			ch := events.Channel{
				Name:     c.Name,
				Perm:     c.Perm,
				Desc:     c.Desc,
				Delivery: c.delivery(),
				Replay:   c.Replay,
			}
			if err := r.hub.Register(ch); err != nil {
				probs = append(probs, err)
				bad = true
				break
			}
		}
		if bad {
			for _, c := range m.Channels {
				r.hub.Unregister(c.Name)
			}
			continue
		}
		r.mods[m.ID] = m
		r.proxies[m.ID] = newUnixProxy(m.Socket, m.ID, r.logger)
		r.order = append(r.order, m.ID)
	}
	return probs
}

// List returns the inventory shown in the UI navigation.
func (r *Registry) List() []*Module {
	r.mu.RLock()
	defer r.mu.RUnlock()
	/* Copies, not the registry's own records: Recheck and SetStates
	 * change those under the lock while a handler is encoding them. */
	out := make([]*Module, 0, len(r.order))
	for _, id := range r.order {
		cp := *r.mods[id]
		out = append(out, &cp)
	}
	return out
}

func (r *Registry) Get(id string) (*Module, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.mods[id]
	if !ok {
		return nil, false
	}
	cp := *m
	return &cp, true
}

func (r *Registry) Proxy(id string) (*httputil.ReverseProxy, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.proxies[id]
	return p, ok
}

/* RecheckOne dials one module's socket and records the answer, returning
 * it. For the moment a module has just been enabled: the ticker's next
 * pass may be thirty seconds away, and a page that says "not running" for
 * a daemon that started a second ago is wrong for all thirty of them. */
func (r *Registry) RecheckOne(id string) bool {
	r.mu.RLock()
	m, ok := r.mods[id]
	var sock string
	var parts []string
	if ok {
		sock = m.Socket
		if m.Group {
			for _, p := range r.mods {
				if p.PartOf == id {
					parts = append(parts, p.ID)
				}
			}
		}
	}
	r.mu.RUnlock()
	if !ok {
		return false
	}
	if m.Group {
		/* A group is running when all its parts are (1.96.0): enabling
		 * Router waits for DNS and DHCP to answer, as enabling the VPN
		 * waits for its daemon. */
		up := len(parts) > 0
		for _, p := range parts {
			if !r.RecheckOne(p) {
				up = false
			}
		}
		return up
	}
	up := false
	if c, err := net.DialTimeout("unix", sock, 300*time.Millisecond); err == nil {
		c.Close()
		up = true
	}
	r.mu.Lock()
	if up {
		m.Available, m.Problem = true, ""
	} else {
		m.Available, m.Problem = false, "module daemon is not running"
	}
	r.mu.Unlock()
	return up
}

// Recheck refreshes the availability flag by re-stat'ing each socket.
func (r *Registry) Recheck() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.mods {
		if m.Group {
			// No socket of its own; see Discover.
			m.Available, m.Problem = true, ""
			continue
		}
		if c, err := net.DialTimeout("unix", m.Socket, 300*time.Millisecond); err == nil {
			c.Close()
			m.Available, m.Problem = true, ""
		} else {
			m.Available, m.Problem = false, "module daemon is not running"
		}
	}
}

// State is one module's row of the broker's core.modules.state.
type State struct {
	ID        string         `json:"id"`
	Enabled   bool           `json:"enabled"`
	Why       string         `json:"why"`
	ForcedOff bool           `json:"forced_off"`
	Changed   time.Time      `json:"changed"`
	By        string         `json:"by"`
	Effect    string         `json:"effect"`
	Notice    map[string]any `json:"notice"`
	Apps      []string       `json:"apps"`
	Packages  []struct {
		Name      string `json:"name"`
		Installed bool   `json:"installed"`
		Size      int64  `json:"size"`
	} `json:"packages"`
}

/* SetStates records what the broker said about which modules are on.
 *
 * A module the broker did not mention keeps what it had: the broker reads
 * the same manifests, so a gap means a manifest that one side rejected,
 * and guessing "off" for it would hide a page over a parse error.
 */
func (r *Registry) SetStates(states []State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, st := range states {
		m, ok := r.mods[st.ID]
		if !ok {
			continue
		}
		m.Enabled, m.Why, m.ForcedOff = st.Enabled, st.Why, st.ForcedOff
		m.Changed, m.By, m.Effect, m.Notice = st.Changed, st.By, st.Effect, st.Notice
		m.Apps = st.Apps
		m.Missing, m.DownloadSize = nil, 0
		for _, p := range st.Packages {
			if !p.Installed {
				m.Missing = append(m.Missing, p.Name)
				m.DownloadSize += p.Size
			}
		}
	}
	/* A hidden module's missing packages are the requiring module's to
	 * install (1.112.0): Apps' row says Podman is missing, and installing
	 * Apps installs it -- the job installs what a module requires first. */
	for _, m := range r.mods {
		for _, id := range m.Requires {
			h, ok := r.mods[id]
			if !ok || !h.Hidden {
				continue
			}
			m.Missing = append(m.Missing, h.Missing...)
			m.DownloadSize += h.DownloadSize
		}
	}
}

// newUnixProxy forwards /api/m/<id>/... to a module daemon's unix socket.
//
// The module trusts panel-api because nothing else can reach its socket, so
// the actor is passed in headers. Those headers are stripped from the inbound
// request first, so a browser cannot forge them.
func newUnixProxy(socket, id string, logger *log.Logger) *httputil.ReverseProxy {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          8,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	target, _ := url.Parse("http://module")

	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/" + strings.TrimPrefix(
				strings.TrimPrefix(pr.In.URL.Path, "/api/m/"+id), "/")
			pr.Out.Host = "module"
			pr.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			logger.Printf("module %s proxy: %v", id, err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`{"error":{"code":"module_unavailable","message":"The module is installed but not responding. Check that its daemon is running."}}`))
		},
		FlushInterval: -1, // stream module responses through unbuffered
	}
}
