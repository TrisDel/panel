package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/fleet"
	"panel/internal/modreg"
	"panel/internal/secret"
	"panel/internal/store"
)

/* Samba's logins come from here, the one place that has the NT hashes
 * (1.116.0): every account, the hash of each enabled one that has it; and
 * the shares are announced for the Mac while the broker says there is one. */
func TestTheShareLoginsGoToTheBrokerAndTheSharesAreAnnounced(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.CreateUser(ctx, "anna", "", "anna's password 1", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	ben, err := st.CreateUser(ctx, "ben", "", "ben's password 22", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDisabled(ctx, ben, true); err != nil {
		t.Fatal(err)
	}

	var got []map[string]any
	shares := 0
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "nas.logins", Module: "nas", AlsoFor: []string{"core"},
		Run: func(_ context.Context, req proto.Request) (any, error) {
			var a struct {
				Accounts []map[string]any `json:"accounts"`
			}
			json.Unmarshal(req.Args, &a)
			got = a.Accounts
			return map[string]any{"shares": shares}, nil
		}})
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1, Registry: reg,
		Auditor: aud, Logger: log.New(io.Discard, "", 0), Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })
	// The NAS module, from its real manifest.
	mods := modreg.New(events.NewHub(), nil)
	mdir := filepath.Join(t.TempDir(), "modules")
	os.MkdirAll(filepath.Join(mdir, "nas"), 0o755)
	man, _ := os.ReadFile("../../etc/module-nas.json")
	os.WriteFile(filepath.Join(mdir, "nas", "module.json"), man, 0o644)
	if errs := mods.Load(mdir); len(errs) > 0 {
		t.Fatal(errs)
	}
	// On, as the broker says (off until it has: NAS is default_off).
	mods.SetStates([]modreg.State{{ID: "nas", Enabled: true}})
	s := New(Config{Store: st, Hub: events.NewHub(), Modules: mods, Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	f := &fleetState{name: "nas", mdns: fleet.NewMDNS(fleet.Announce{Instance: "nas-AB12", Port: 443}, nil, nil)}

	s.pushShareLogins(ctx, f)
	hashes := map[string]any{}
	for _, a := range got {
		hashes[a["username"].(string)] = a["nt_hash"]
	}
	if len(hashes) != 2 || hashes["anna"] != secret.NTHash("anna's password 1") || hashes["ben"] != "" {
		t.Errorf("sent: %v", got)
	}
	/* Share-only accounts go too, marked (1.119.0); one whose name a panel
	 * account has since been given does not -- the panel account is the one. */
	if err := st.AddShareAccount(ctx, "tv", "TV", "tv password"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddShareAccount(ctx, "cleo", "", "cleo pw"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "cleo", "", "cleo's panel pw", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	s.pushShareLogins(ctx, f)
	only := map[string]any{}
	for _, a := range got {
		if a["share_only"] == true {
			only[a["username"].(string)] = a["nt_hash"]
		}
	}
	if len(only) != 1 || only["tv"] != secret.NTHash("tv password") {
		t.Errorf("share-only sent: %v (all: %v)", only, got)
	}
	st.DeleteShareAccount(ctx, "tv")
	st.DeleteShareAccount(ctx, "cleo")
	if len(f.mdns.Services()) != 0 {
		t.Error("announced with no share")
	}
	shares = 1
	s.pushShareLogins(ctx, f)
	if ss := f.mdns.Services(); len(ss) != 2 || ss[0].Type != "_smb._tcp.local." || ss[0].Instance != "nas" || ss[0].Port != 445 {
		t.Errorf("announced: %+v", ss)
	}
	shares = 0
	s.pushShareLogins(ctx, f)
	if len(f.mdns.Services()) != 0 {
		t.Error("still announced with the shares gone")
	}
	// NAS off: nothing sent -- the broker would refuse, and audit each refusal -- and nothing announced.
	shares, got = 1, nil
	s.pushShareLogins(ctx, f)
	mods.SetStates([]modreg.State{{ID: "nas", Enabled: false}})
	got = nil
	s.pushShareLogins(ctx, f)
	if got != nil || len(f.mdns.Services()) != 0 {
		t.Errorf("with NAS off: sent %v, announced %v", got, f.mdns.Services())
	}
}
