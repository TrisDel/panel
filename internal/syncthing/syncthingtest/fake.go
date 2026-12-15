/* Package syncthingtest is a stand-in Syncthing for tests: the endpoints
 * the panel uses, as Syncthing 2.1.5 answers them -- the key only in the
 * X-API-Key header, and a password kept hashed, as Syncthing keeps it (bcrypt there). No real
 * Syncthing can be pulled where the tests run. */
package syncthingtest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Server is the fake.
type Server struct {
	*httptest.Server
	*Handler
}

// Handler serves the fake's endpoints.
type Handler struct {
	Mu       sync.Mutex
	Key      string
	User     string
	Password string // the hash
	Address  string // 127.0.0.1:8384 until changed, as Syncthing's default
	Patches  int
	Down     bool
}

// New starts a fake with a key.
func New(key string) *Server {
	h := NewHandler(key)
	return &Server{Server: httptest.NewServer(h), Handler: h}
}

// NewHandler is the fake without a listener (scripts/fake-syncthing).
func NewHandler(key string) *Handler { return &Handler{Key: key, Address: "127.0.0.1:8384"} }

// WriteConfig writes a config.xml with the key, as Syncthing does at its first start.
func WriteConfig(path, key string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(fmt.Sprintf(`<configuration version="51">
    <folder id="default" label="Default Folder" path="/var/syncthing/Sync"></folder>
    <gui enabled="true" tls="false" sendBasicAuthPrompt="false">
        <address>0.0.0.0:8384</address>
        <apikey>%s</apikey>
        <theme>default</theme>
    </gui>
</configuration>
`, key)), 0o600)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.Down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/rest/noauth/health" {
		json.NewEncoder(w).Encode(map[string]string{"status": "OK"})
		return
	}
	if r.Header.Get("X-API-Key") != h.Key || r.URL.Query().Get("api_key") != "" {
		http.Error(w, "CSRF Error", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/rest/config/gui" && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(map[string]any{"user": h.User, "password": h.Password, "apiKey": h.Key,
			"address": h.Address})
	case r.URL.Path == "/rest/config/gui" && r.Method == http.MethodPatch:
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h.Patches++
		if u, ok := in["user"].(string); ok {
			h.User = u
		}
		if a, ok := in["address"].(string); ok {
			h.Address = a
		}
		if p, ok := in["password"].(string); ok {
			if strings.HasPrefix(p, "$2") {
				h.Password = p
			} else {
				h.Password = hash(p)
			}
		}
	default:
		http.NotFound(w, r)
	}
}

// Check says whether password is the one kept.
func (h *Handler) Check(password string) bool {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.Password == hash(password)
}

/* hash stands in for bcrypt: "$2" first, as Syncthing's hashes are, and
 * not the password. The panel has no bcrypt of its own to test with. */
func hash(p string) string {
	sum := sha256.Sum256([]byte(p))
	return "$2fake$" + hex.EncodeToString(sum[:])
}
