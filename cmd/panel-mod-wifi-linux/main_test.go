package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/hostapdconf"
	"panel/internal/qr"
)

/* The daemon between the page and the broker (1.145.0): the reading with
 * the devices named from their leases and the join code made from the
 * settings; a change sent as the broker's commit with three minutes; a
 * refusal said as the page reads it; and who may only look kept from it. */
func TestTheWiFiDaemon(t *testing.T) {
	var committed map[string]any
	ap := true
	commitAnswer := map[string]any{"ok": true}
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "wifi.state", Module: "wifi", Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"iface": "wlan0", "radio": map[string]any{"phy": "phy0", "ap": ap},
				"channels": map[string]any{"2.4": []int{1, 6, 11}},
				"settings": map[string]any{"iface": "wlan0", "ssid": "Home", "passphrase": "correct horse", "band": "2.4", "country": "NL"},
				"running":  true, "lan": true,
				"stations": []map[string]any{{"mac": "aa:bb:cc:dd:ee:01", "signal_dbm": -50}, {"mac": "aa:bb:cc:dd:ee:02", "signal_dbm": -70}}}, nil
		}})
	reg.Add(&bserver.Verb{Name: "wifi.conf.commit", Module: "wifi", Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			json.Unmarshal(req.Args, &committed)
			return commitAnswer, nil
		}})
	forwarded := ""
	for _, name := range []string{"wifi.conf.confirm", "wifi.conf.extend", "wifi.conf.rollback"} {
		name := name
		reg.Add(&bserver.Verb{Name: name, Module: "wifi", Summary: "stand-in",
			Run: func(ctx context.Context, req proto.Request) (any, error) {
				forwarded = name + " " + string(req.Args)
				return map[string]any{"ok": true}, nil
			}})
	}
	dir, _ := os.MkdirTemp("", "wifib")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "wifi"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	brk := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { brk.Close() })
	leases := filepath.Join(dir, "dnsmasq.leases")
	os.WriteFile(leases, []byte("1900000000 aa:bb:cc:dd:ee:01 192.168.50.20 iphone 01:aa:bb:cc:dd:ee:01\n"), 0o644)
	h := routes(log.New(io.Discard, "", 0), leases, brk)

	ask := func(grants, method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Panel-Grants", grants)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, ov := ask("wifi.access", "GET", "/overview", "")
	if code != http.StatusOK || ov["iface"] != "wlan0" || ov["radio"] != true || ov["ap"] != true || ov["running"] != true || ov["window_seconds"] != float64(180) {
		t.Fatalf("/overview: %d %v", code, ov)
	}
	st, _ := ov["stations"].([]any)
	if len(st) != 2 || st[0].(map[string]any)["name"] != "iphone" || st[0].(map[string]any)["address"] != "192.168.50.20" || st[1].(map[string]any)["name"] != nil {
		t.Errorf("the devices, named from their leases: %v", ov["stations"])
	}
	want, _ := qr.Encode(hostapdconf.QRText("Home", "correct horse"))
	rows, _ := ov["join_code"].([]any)
	if len(rows) != len(want.Rows()) || rows[0] != want.Rows()[0] || rows[len(rows)-1] != want.Rows()[len(rows)-1] {
		t.Errorf("the join code is not the settings': %d rows", len(rows))
	}

	// A radio that cannot be an access point: said, for the page to offer no form.
	ap = false
	if _, ov := ask("wifi.access", "GET", "/overview", ""); ov["ap"] != false || ov["radio"] != true {
		t.Errorf("a radio that cannot be an access point: %v %v", ov["radio"], ov["ap"])
	}

	if code, _ := ask("wifi.access", "POST", "/apply", `{"settings":{"ssid":"Attic"}}`); code != http.StatusForbidden || committed != nil {
		t.Errorf("a change by who may only look: %d %v", code, committed)
	}
	if code, _ := ask("wifi.write", "GET", "/overview", ""); code != http.StatusForbidden {
		t.Errorf("the reading without wifi.access: %d", code)
	}

	code, out := ask("wifi.access wifi.write", "POST", "/apply",
		`{"settings":{"iface":"wlan0","ssid":"Attic","passphrase":"correct horse","band":"5","channel":36,"country":"NL"}}`)
	model, _ := committed["model"].(map[string]any)
	if code != http.StatusOK || out["ok"] != true || committed["window_sec"] != float64(180) || model["ssid"] != "Attic" || model["channel"] != float64(36) ||
		committed["note"] != "Wi-Fi: Attic, 5 GHz" {
		t.Errorf("the change: %d %v, committed %v", code, out, committed)
	}
	commitAnswer = map[string]any{"ok": false, "problem": "The password is 8 to 63 characters."}
	if _, out := ask("wifi.write", "POST", "/apply", `{"settings":{"ssid":"Attic","passphrase":"short"}}`); out["error"] != "The password is 8 to 63 characters." {
		t.Errorf("a refusal: %v", out)
	}
	if code, out := ask("wifi.write", "POST", "/apply", `not json`); code != http.StatusBadRequest || out["error"] == nil {
		t.Errorf("not JSON: %d %v", code, out)
	}

	// Keep, more time, undo: each to its verb, for wifi.write only.
	for path, verb := range map[string]string{"/confirm": "wifi.conf.confirm", "/extend": "wifi.conf.extend", "/rollback": "wifi.conf.rollback"} {
		forwarded = ""
		if code, _ := ask("wifi.access", "POST", path, `{"token":"t"}`); code != http.StatusForbidden || forwarded != "" {
			t.Errorf("%s by who may only look: %d %q", path, code, forwarded)
		}
		if _, out := ask("wifi.write", "POST", path, `{"token":"t"}`); out["ok"] != true || forwarded != verb+` {"token":"t"}` {
			t.Errorf("%s: %v, forwarded %q", path, out, forwarded)
		}
	}
}
