// Command fake-syncthing is a stand-in Syncthing for scripts/smoke.sh
// (1.109.0): package syncthingtest on a port of its own, its key written
// into a config.xml where the installed Syncthing's would be, and /_state
// saying what it was asked. Not shipped.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"

	"panel/internal/syncthing/syncthingtest"
)

func main() {
	portFile := flag.String("port-file", "", "where to write the port it listens on")
	config := flag.String("config", "", "the config.xml to write its key into")
	flag.Parse()
	b := make([]byte, 16)
	rand.Read(b)
	key := hex.EncodeToString(b)
	if *config != "" {
		if err := syncthingtest.WriteConfig(*config, key); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	st := syncthingtest.NewHandler(key)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *portFile != "" {
		os.WriteFile(*portFile, []byte(fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)), 0o644)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_state", func(w http.ResponseWriter, r *http.Request) {
		st.Mu.Lock()
		user, patches, set := st.User, st.Patches, st.Password != ""
		st.Mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"user": user, "password_set": set, "patches": patches})
	})
	mux.HandleFunc("GET /_check", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]bool{"ok": st.Check(r.URL.Query().Get("password"))})
	})
	mux.Handle("/", st)
	http.Serve(ln, mux)
}
