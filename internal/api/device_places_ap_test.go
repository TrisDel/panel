package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Sorting a device tells the access points (1.223.0): the whole list of
 * things and visitors' devices, so one sorted back is taken off; and the
 * household page carries Wi-Fi for guests, with its code, while it is on. */
func TestSortingTellsTheAccessPoints(t *testing.T) {
	var mu sync.Mutex
	var sent []map[string]string
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "ap.moves.set", Module: "ap", AlsoFor: []string{"core"}, Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				Moves map[string]string `json:"moves"`
			}
			json.Unmarshal(req.Args, &a)
			mu.Lock()
			sent = append(sent, a.Moves)
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}})
	reg.Add(&bserver.Verb{Name: "ap.guest", Module: "ap", AlsoFor: []string{"core"},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"guest": map[string]any{"on": true, "ssid": "HomeWiFi Guest", "passphrase": "welkom-bij-ons-42"},
				"networks": map[string]bool{"guest": true, "isolated": true}, "aps": 1}, nil
		}})
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })

	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	tv, phone := "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"
	st.RecordDevicesSeen(ctx, []string{tv, phone}, nil, nil, nil)
	if _, got := admin.do("POST", "/api/device-place", `{"macs":["`+tv+`"],"place":"isolated"}`); got["ok"] != true || got["problem"] != nil {
		t.Fatalf("sorted: %v", got)
	}
	admin.do("POST", "/api/device-place", `{"macs":["`+phone+`"],"place":"guest"}`)
	admin.do("POST", "/api/device-place", `{"macs":["`+tv+`"],"place":"home"}`)
	mu.Lock()
	if len(sent) != 3 || sent[0][tv] != "isolated" || sent[1][phone] != "guest" || len(sent[2]) != 1 || sent[2][phone] != "guest" {
		t.Errorf("sent: %v", sent)
	}
	mu.Unlock()
	if _, got := admin.do("GET", "/api/device-places", ""); got["moves"] != true {
		t.Errorf("moves: %v", got["moves"])
	}
	_, hh := admin.do("GET", "/api/household", "")
	wifi, _ := hh["wifi"].(map[string]any)
	g, _ := wifi["guest"].(map[string]any)
	if g["name"] != "HomeWiFi Guest" || g["password"] != "welkom-bij-ons-42" || len(g["join_code"].([]any)) < 21 {
		t.Errorf("household's guest Wi-Fi: %v", hh["wifi"])
	}
}
