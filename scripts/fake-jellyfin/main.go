// Command fake-jellyfin is a stand-in Jellyfin for scripts/smoke.sh
// (1.108.0): package jellyfintest on a port of its own, with one client
// playing, and /_state saying what it was asked. Not shipped.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"

	"panel/internal/jellyfin/jellyfintest"
)

func main() {
	portFile := flag.String("port-file", "", "where to write the port it listens on")
	password := flag.String("admin-password", "secret", "the administrator's password")
	flag.Parse()
	jf := jellyfintest.NewHandler()
	jf.Users["admin"] = jellyfintest.User{Password: *password, Admin: true}
	jf.Sessions = []jellyfintest.Session{{ID: "s1", User: "anna", Client: "Jellyfin Android TV",
		Device: "Living room", DeviceID: "tv", Title: "Heat", Kind: "Movie", Seconds: 60, Length: 10200,
		Control: true, Playing: true}}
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
		jf.Mu.Lock()
		defer jf.Mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"keys": len(jf.Keys), "signed_in": len(jf.Tokens),
			"commands": jf.Commands, "logins": jf.LoggedIn})
	})
	mux.Handle("/", jf)
	http.Serve(ln, mux)
}
