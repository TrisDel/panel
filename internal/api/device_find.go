package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"panel/internal/httpx"
	"panel/internal/qr"
)

/* Which device is which (1.197.0; design/appliances.md, decisions 391-392).
 *
 * Five phones that all call themselves "iPhone" are told apart by being
 * asked. Two ways, each a short-lived token held here, in memory:
 *
 *   - "here": the Network page shows a QR code; the phone opens it -- a
 *     link to /here/<token> -- and the panel takes the address the phone
 *     came from to the device that has it. The page polling the token is
 *     told, and asks what to call it. The phone's page says only "found":
 *     nothing about any device, no sign-in. The link is plain HTTP, to the
 *     panel's port 80, so a phone needs no certificate it does not trust;
 *     the token is all it carries, used once, for ten minutes. Somebody
 *     reading it off the air could at most say that their device is the
 *     one looked for -- the page shows the device found, its address and
 *     maker, before anything is named.
 *
 *   - "listen": a plug, a bulb or a camera has no screen. The page listens
 *     and the person switches it off and on; it asks for an address again,
 *     panel-dhcp-device writes that down, and the net module's /asked says
 *     who asked since the listening began.
 *
 * Both for who may name devices (core.user.write). */

const (
	findLife = 10 * time.Minute
	findMax  = 16
)

type findToken struct {
	kind    string // "here" or "listen"
	by      string
	created time.Time
	found   *foundDevice
	// refused is why a visit to /here could not say which device it was.
	refused string
}

type findBook struct {
	mu     sync.Mutex
	tokens map[string]*findToken
}

// foundDevice is a device a token found, as the page shows it.
type foundDevice struct {
	MAC    string `json:"mac"`
	Addr   string `json:"addr,omitempty"`
	At     int64  `json:"at"`
	Name   string `json:"name,omitempty"`  // what the panel calls it now
	Own    string `json:"own,omitempty"`   // what it calls itself
	Given  string `json:"given,omitempty"` // the name somebody gave it
	Kind   string `json:"kind,omitempty"`  // the kind given (an id)
	Guess  string `json:"guess,omitempty"` // what the panel guesses it is
	Maker  string `json:"maker,omitempty"`
	Person int64  `json:"person,omitempty"` // whose it is
}

func (b *findBook) put(t *findToken) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tokens == nil {
		b.tokens = map[string]*findToken{}
	}
	for k, v := range b.tokens {
		if time.Since(v.created) > findLife {
			delete(b.tokens, k)
		}
	}
	if len(b.tokens) >= findMax {
		return "", fmt.Errorf("too many devices are being looked for at once: wait a few minutes")
	}
	b.tokens[id] = t
	return id, nil
}

func (b *findBook) get(id string) *findToken {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.tokens[id]
	if t == nil || time.Since(t.created) > findLife {
		return nil
	}
	return t
}

var findHostRE = regexp.MustCompile(`^[A-Za-z0-9.-]{1,100}$|^\[[0-9A-Fa-f:.]{2,60}\]$`)

// handleDeviceFindStart is POST /api/device-find: {kind: here|listen, host}.
func (s *Server) handleDeviceFindStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
		Host string `json:"host"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	u := httpx.User(r.Context())
	t := &findToken{kind: req.Kind, by: u.Username, created: time.Now()}
	switch req.Kind {
	case "here":
		host := strings.TrimSpace(req.Host)
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		if !findHostRE.MatchString(host) {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "the panel's address could not be read from the page"})
			return
		}
		id, err := s.finds.put(t)
		if err != nil {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
			return
		}
		link := "http://" + host + "/here/" + id
		out := map[string]any{"ok": true, "token": id, "url": link, "expires": t.created.Add(findLife).Unix()}
		if c, err := qr.Encode(link); err == nil {
			out["code"] = c.Rows()
		}
		httpx.JSON(w, http.StatusOK, out)
	case "listen":
		id, err := s.finds.put(t)
		if err != nil {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "token": id, "since": t.created.Unix(), "expires": t.created.Add(findLife).Unix()})
	default:
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "here or listen"})
	}
}

// handleDeviceFindState is GET /api/device-find/{token}: what it found so far.
func (s *Server) handleDeviceFindState(w http.ResponseWriter, r *http.Request) {
	t := s.finds.get(r.PathValue("token"))
	if t == nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "gone": true, "problem": "this has run out: start again"})
		return
	}
	s.finds.mu.Lock()
	found, refused := t.found, t.refused
	s.finds.mu.Unlock()
	switch t.kind {
	case "here":
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "found": found, "refused": refused})
	default:
		var got struct {
			Asked []struct {
				MAC      string `json:"mac"`
				When     int64  `json:"when"`
				Hostname string `json:"hostname"`
			} `json:"asked"`
		}
		/* A second before the listening began: the record's time is whole
		 * seconds. */
		since := t.created.Add(-time.Second).Unix()
		if err := s.moduleGetAs(r.Context(), "net", fmt.Sprintf("/asked?since=%d", since), "net.access", &got); err != nil {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "asked": []any{},
				"problem": "the panel cannot hear devices ask for addresses: the Network module is not answering"})
			return
		}
		out := []foundDevice{}
		for _, a := range got.Asked {
			d := s.describeDevice(r.Context(), a.MAC, "")
			d.At = a.When
			if d.Own == "" {
				d.Own = a.Hostname
			}
			out = append(out, d)
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "asked": out})
	}
}

// describeDevice is a device as the finding pages show it: what it is called, and by whom.
func (s *Server) describeDevice(ctx context.Context, mac, addr string) foundDevice {
	mac = strings.ToLower(mac)
	d := foundDevice{MAC: mac, Addr: addr, At: time.Now().Unix()}
	if seen, err := s.cfg.Store.DeviceSeenByMAC(ctx); err == nil {
		if x, ok := seen[mac]; ok {
			d.Own = x.Name
			if d.Addr == "" {
				d.Addr = x.LastAddr
			}
		}
	}
	var pulse struct {
		Devices []struct {
			MAC    string `json:"mac"`
			Device *struct {
				Kind  string `json:"kind"`
				Maker string `json:"maker"`
			} `json:"device"`
		} `json:"devices"`
	}
	if s.moduleGetAs(ctx, "net", "/pulse", "net.access", &pulse) == nil {
		for _, p := range pulse.Devices {
			if strings.EqualFold(p.MAC, mac) && p.Device != nil {
				d.Guess, d.Maker = p.Device.Kind, p.Device.Maker
			}
		}
	}
	if l, ok := s.givenLabels(ctx)[mac]; ok {
		d.Given, d.Kind = l.Name, l.Kind
	}
	if owners, err := s.cfg.Store.DeviceOwners(ctx); err == nil {
		d.Person = owners[mac]
	}
	d.Name = s.deviceLabels(ctx)[mac]
	return d
}

/* macOfAddr is the device that has an address on the home network now:
 * the net module's reading, else the panel's record of where each device
 * was last seen. "" when none does. */
func (s *Server) macOfAddr(ctx context.Context, ip string) string {
	want, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	want = want.Unmap().WithZone("")
	same := func(a string) bool {
		if i := strings.IndexByte(a, '/'); i >= 0 {
			a = a[:i]
		}
		got, err := netip.ParseAddr(a)
		return err == nil && got.Unmap().WithZone("") == want
	}
	var pulse struct {
		Devices []struct {
			MAC       string `json:"mac"`
			Addresses []struct {
				Addr string `json:"addr"`
			} `json:"addresses"`
		} `json:"devices"`
	}
	if s.moduleGetAs(ctx, "net", "/pulse", "net.access", &pulse) == nil {
		for _, d := range pulse.Devices {
			for _, a := range d.Addresses {
				if same(a.Addr) {
					return strings.ToLower(d.MAC)
				}
			}
		}
	}
	if seen, err := s.cfg.Store.DevicesSeen(ctx); err == nil {
		for _, d := range seen { // newest first: an address given again goes to who has it now
			if same(d.LastAddr) {
				return strings.ToLower(d.MAC)
			}
		}
	}
	return ""
}

/* HereHandler is GET /here/{token}: the device that opens it is the one
 * being looked for. Served on the panel's port and on port 80 (plain
 * HTTP; behindProxy false there: the address is the connection's). It
 * answers a few sentences and nothing else -- no session is read or set. */
func (s *Server) HereHandler(behindProxy bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("token")
		if id == "" {
			id = strings.TrimPrefix(r.URL.Path, "/here/")
		}
		ip := ""
		if behindProxy {
			ip = s.clientIP(r)
		} else if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			ip = h
		}
		say := func(status int, title, text string) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.WriteHeader(status)
			fmt.Fprintf(w, "<!doctype html><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">"+
				"<title>%s</title><h1>%s</h1><p>%s</p>\n", html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
		}
		t := s.finds.get(id)
		if t == nil || t.kind != "here" {
			say(http.StatusNotFound, "This code has run out", "Make a new one on the panel's Network page and scan it again.")
			return
		}
		s.finds.mu.Lock()
		taken := t.found != nil
		s.finds.mu.Unlock()
		if taken {
			say(http.StatusConflict, "Used already", "Another device opened this code first. Make a new one on the panel and scan it with this device.")
			return
		}
		mac := s.macOfAddr(r.Context(), ip)
		if mac == "" {
			s.finds.mu.Lock()
			t.refused = "a device at " + ip + " opened the code, and the panel does not know which device that is"
			s.finds.mu.Unlock()
			say(http.StatusOK, "Not found", "The panel sees this device at "+ip+" and cannot tell which of its devices that is. "+
				"Is it on the home Wi-Fi rather than mobile data? Try again in a minute.")
			return
		}
		d := s.describeDevice(r.Context(), mac, ip)
		s.finds.mu.Lock()
		if t.found == nil {
			t.found = &d
		}
		s.finds.mu.Unlock()
		say(http.StatusOK, "Found", "The panel knows which device this is now. Go back to it: it asks what to call this one. You can close this page.")
	})
}
