/* Package jellyfintest is a stand-in Jellyfin for tests: the endpoints the
 * panel uses, as Jellyfin 12.1's controllers answer them, and strict where
 * Jellyfin is -- the token only in the MediaBrowser header (12.0 turned
 * X-Emby-Token and ?api_key= off by default), keys only for administrators,
 * and a command's sender needing a device id (LogSessionActivity throws
 * without one). No real Jellyfin can be pulled where the tests run. */
package jellyfintest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
)

// User is an account in the fake.
type User struct {
	Password string
	Admin    bool
}

// Session is a client of the fake.
type Session struct {
	ID, User, Client, Device, DeviceID string
	Title, Series                      string
	Season, Episode                    int
	Kind                               string
	Seconds, Length                    int64
	Paused, Control                    bool
	Playing                            bool
}

// Server is the fake.
type Server struct {
	*httptest.Server
	Mu       sync.Mutex
	Users    map[string]User
	Tokens   map[string]string // sign-in token -> user
	Keys     map[string]string // API key -> app
	Sessions []Session
	Commands []string // "session command", as sent
	LoggedIn int      // sign-ins
	// Wizard is setup finished; firstUser, that the first user was made.
	Wizard    bool
	firstUser bool
	/* Encoding is the "encoding" named configuration (1.126.0), as
	 * Jellyfin keeps it: its defaults, with no hardware acceleration. */
	Encoding map[string]any
	n        int
}

// New starts a fake with one administrator, "admin"/"secret", and a
// viewer, "kid"/"pw".
func New() *Server {
	s := NewHandler()
	s.Server = httptest.NewServer(s)
	return s
}

// NewHandler is the fake unstarted, for a listener of the caller's own
// (scripts/fake-jellyfin, which smoke runs).
func NewHandler() *Server {
	return &Server{Users: map[string]User{"admin": {"secret", true}, "kid": {"pw", false}},
		Tokens: map[string]string{}, Keys: map[string]string{}, Wizard: true,
		Encoding: map[string]any{"EncodingThreadCount": -1.0, "HardwareAccelerationType": "none",
			"VaapiDevice": "/dev/dri/renderD128", "EnableHardwareEncoding": true,
			"HardwareDecodingCodecs": []any{"h264", "vc1"}, "EnableTonemapping": false}}
}

// ServeHTTP answers as Jellyfin would.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.serve(w, r) }

var pairRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

// auth is the MediaBrowser header's fields, or nil if it is not one.
func auth(r *http.Request) map[string]string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "MediaBrowser ") {
		return nil
	}
	out := map[string]string{}
	for _, m := range pairRE.FindAllStringSubmatch(h, -1) {
		out[m[1]] = m[2]
	}
	return out
}

func (s *Server) token() string {
	s.n++
	return fmt.Sprintf("%032x", s.n)
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	a := auth(r)
	if r.URL.Query().Get("api_key") != "" || r.Header.Get("X-Emby-Token") != "" {
		// Legacy authorization is off: the token is not seen at all.
		a = nil
	}
	tok := ""
	if a != nil {
		tok = a["Token"]
	}
	user, signedIn := s.Tokens[tok]
	_, isKey := s.Keys[tok]
	admin := isKey || (signedIn && s.Users[user].Admin)
	path := r.URL.Path

	switch {
	case r.Method == "GET" && path == "/health":
		// Jellyfin's health check: "Healthy", no token.
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "Healthy")
		return
	case r.Method == "GET" && path == "/System/Info/Public":
		write(w, map[string]any{"ServerName": "pi", "Version": "12.1.0", "StartupWizardCompleted": s.Wizard})
		return
	case strings.HasPrefix(path, "/Startup/"):
		// Open until setup is finished; then an administrator's only.
		if s.Wizard {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "GET" && path == "/Startup/User":
			s.firstUser = true
			write(w, map[string]any{"Name": "root"})
		case r.Method == "POST" && path == "/Startup/User":
			var body struct{ Name, Password string }
			json.NewDecoder(r.Body).Decode(&body)
			if !s.firstUser {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if body.Password == "" {
				http.Error(w, "Password must not be empty", http.StatusBadRequest)
				return
			}
			s.Users[body.Name] = User{Password: body.Password, Admin: true}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "POST" && path == "/Startup/Complete":
			s.Wizard = true
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	case r.Method == "POST" && path == "/Users/AuthenticateByName":
		if a == nil || a["DeviceId"] == "" || a["Client"] == "" {
			http.Error(w, "Client and DeviceId are required", http.StatusBadRequest)
			return
		}
		var body struct{ Username, Pw string }
		json.NewDecoder(r.Body).Decode(&body)
		u, ok := s.Users[body.Username]
		if !ok || u.Password != body.Pw {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		t := s.token()
		s.Tokens[t] = body.Username
		s.LoggedIn++
		write(w, map[string]any{"AccessToken": t, "User": map[string]any{"Name": body.Username,
			"Policy": map[string]any{"IsAdministrator": u.Admin}}})
		return
	}
	if !signedIn && !isKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == "POST" && path == "/Sessions/Logout":
		delete(s.Tokens, tok)
		w.WriteHeader(http.StatusNoContent)
	case path == "/Auth/Keys" && r.Method == "GET":
		if !admin {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var items []map[string]any
		for k, app := range s.Keys {
			items = append(items, map[string]any{"AccessToken": k, "AppName": app})
		}
		write(w, map[string]any{"Items": items, "TotalRecordCount": len(items)})
	case path == "/Auth/Keys" && r.Method == "POST":
		if !admin {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		app := r.URL.Query().Get("app")
		if app == "" {
			http.Error(w, "app is required", http.StatusBadRequest)
			return
		}
		s.Keys[s.token()] = app
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/Auth/Keys/") && r.Method == "DELETE":
		if !admin {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		delete(s.Keys, strings.TrimPrefix(path, "/Auth/Keys/"))
		w.WriteHeader(http.StatusNoContent)
	case path == "/System/Configuration/encoding":
		if !admin {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "GET" {
			write(w, s.Encoding)
			return
		}
		var in map[string]any
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.Encoding = in
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "GET" && path == "/Sessions":
		var out []map[string]any
		for _, x := range s.Sessions {
			m := map[string]any{"Id": x.ID, "UserName": x.User, "Client": x.Client,
				"DeviceName": x.Device, "DeviceId": x.DeviceID, "SupportsMediaControl": x.Control,
				"LastActivityDate": "2026-09-30T12:00:00.0000000Z"}
			if x.Playing {
				item := map[string]any{"Name": x.Title, "Type": x.Kind, "RunTimeTicks": x.Length * 10_000_000}
				if x.Series != "" {
					item["SeriesName"], item["ParentIndexNumber"], item["IndexNumber"] = x.Series, x.Season, x.Episode
				}
				m["NowPlayingItem"] = item
				m["PlayState"] = map[string]any{"PositionTicks": x.Seconds * 10_000_000, "IsPaused": x.Paused}
			}
			out = append(out, m)
		}
		write(w, out)
	case r.Method == "POST" && strings.HasPrefix(path, "/Sessions/") && strings.Contains(path, "/Playing/"):
		if a["DeviceId"] == "" {
			http.Error(w, "Device Id cannot be null or empty", http.StatusInternalServerError)
			return
		}
		rest := strings.TrimPrefix(path, "/Sessions/")
		id, cmd, _ := strings.Cut(rest, "/Playing/")
		for i := range s.Sessions {
			if s.Sessions[i].ID != id {
				continue
			}
			s.Commands = append(s.Commands, id+" "+cmd)
			switch cmd {
			case "Pause":
				s.Sessions[i].Paused = true
			case "Unpause":
				s.Sessions[i].Paused = false
			case "Stop":
				s.Sessions[i].Playing = false
			default:
				http.Error(w, "not a command", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
