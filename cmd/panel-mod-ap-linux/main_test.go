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

	"panel/internal/broker/proto"
)

// fakeBroker answers the ap verbs as the broker would, and remembers what it was asked.
type fakeBroker struct {
	asked []string
	args  []string
	list  string
	fail  error
}

func (f *fakeBroker) Call(ctx context.Context, verb string, args any, actor proto.Actor, out any) error {
	b, _ := json.Marshal(args)
	f.asked = append(f.asked, verb+" "+actor.User)
	f.args = append(f.args, string(b))
	if f.fail != nil {
		return f.fail
	}
	answer := `{"ok":true}`
	if verb == "ap.list" {
		answer = f.list
	}
	return json.Unmarshal([]byte(answer), out)
}

const twoAPs = `{"aps":[
 {"id":"a1","addr":"192.168.1.2","name":"Hallway","online":true,"radios":[{"id":"*1","name":"wifi1","ssid":"Home"}],
  "stations":[{"mac":"AA:BB:CC:00:00:01","radio":"wifi1","signal_dbm":-50,"connected_sec":60},{"mac":"AA:BB:CC:00:00:02","radio":"wifi1"}]},
 {"id":"a2","addr":"192.168.1.3","name":"Attic","online":false,"problem":"It is not answering.","radios":[],"stations":[]}],
 "pending":null,"channels":{"2.4":[{"mhz":2412,"channel":1}]}}`

func serve(t *testing.T, f *fakeBroker) http.Handler {
	dir := t.TempDir()
	leases := filepath.Join(dir, "dnsmasq.leases")
	os.WriteFile(leases, []byte("1999999999 aa:bb:cc:00:00:01 192.168.1.20 iphone 01:aa:bb:cc:00:00:01\n"), 0o644)
	return routes(log.New(io.Discard, "", 0), leases, f)
}

func do(h http.Handler, method, path, grants, body string) (int, map[string]any) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Panel-Grants", grants)
	r.Header.Set("X-Panel-User", "robin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestThePageReadsTheAPsWithTheDevicesNamed(t *testing.T) {
	f := &fakeBroker{list: twoAPs}
	h := serve(t, f)
	code, out := do(h, "GET", "/overview", "ap.access", "")
	if code != 200 {
		t.Fatal(code, out)
	}
	aps := out["aps"].([]any)
	st := aps[0].(map[string]any)["stations"].([]any)
	s0, s1 := st[0].(map[string]any), st[1].(map[string]any)
	if s0["mac"] != "aa:bb:cc:00:00:01" || s0["name"] != "iphone" || s0["address"] != "192.168.1.20" || s1["name"] != nil {
		t.Errorf("devices: %v", st)
	}
	if out["window_seconds"] != float64(180) || out["may_change"] != false {
		t.Errorf("%v", out)
	}
	if f.asked[0] != "ap.list robin" || f.args[0] != `{"fresh":false,"seen":[]}` {
		t.Errorf("asked %v %v", f.asked, f.args)
	}
	do(h, "GET", "/overview?fresh=1", "ap.access ap.write", "")
	if f.args[1] != `{"fresh":true,"seen":[]}` {
		t.Errorf("fresh: %v", f.args)
	}
}

func TestWhoMayDoWhat(t *testing.T) {
	f := &fakeBroker{list: twoAPs}
	h := serve(t, f)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/add", `{"address":"192.168.1.2","user":"admin","password":"x"}`},
		{"POST", "/forget", `{"id":"a1"}`},
		{"POST", "/apply", `{"ap":"a1","radio":"*1","ssid":"x"}`},
		{"POST", "/confirm", `{"token":"t"}`},
		{"POST", "/rollback", `{}`},
		{"POST", "/dismiss", `{"mac":"38:32:7a:00:cf:41"}`},
		{"POST", "/takeover", `{"id":"a1"}`},
		{"POST", "/guest", `{"on":true,"ssid":"G","passphrase":"welkom-bij-ons"}`},
	} {
		if code, _ := do(h, c.method, c.path, "ap.access", c.body); code != http.StatusForbidden {
			t.Errorf("%s with ap.access only: %d", c.path, code)
		}
	}
	if code, _ := do(h, "GET", "/overview", "net.access", ""); code != http.StatusForbidden {
		t.Errorf("the page without ap.access: %d", code)
	}
	if len(f.asked) != 0 {
		t.Errorf("the broker was asked: %v", f.asked)
	}
}

func TestAChangeIsSentWithItsWindow(t *testing.T) {
	f := &fakeBroker{list: twoAPs}
	h := serve(t, f)
	// The window is the module's, whatever the page says.
	if code, out := do(h, "POST", "/apply", "ap.write", `{"ap":"a1","radio":"*1","ssid":"Thuis","window_sec":900}`); code != 200 || out["ok"] != true {
		t.Fatal(code, out)
	}
	if f.asked[0] != "ap.wifi.commit robin" || f.args[0] != `{"ap":"a1","radio":"*1","ssid":"Thuis","window_sec":180}` {
		t.Errorf("%v %v", f.asked, f.args)
	}
	// A refusal is said in its words.
	f.fail = &proto.Error{Code: proto.CodeFailed, Message: "a change to an access point's Wi-Fi is waiting to be kept or undone"}
	if _, out := do(h, "POST", "/apply", "ap.write", `{"ap":"a1","radio":"*1","ssid":"x"}`); out["error"] != "a change to an access point's Wi-Fi is waiting to be kept or undone" {
		t.Errorf("%v", out)
	}
}

func TestGuestWiFiIsSentWithItsWindowAndItsCodeShown(t *testing.T) {
	f := &fakeBroker{list: `{"aps":[],"guest":{"on":true,"ssid":"HomeWiFi Guest","passphrase":"welkom-bij-ons-42"},"networks":{"guest":true,"isolated":false}}`}
	h := serve(t, f)
	if code, out := do(h, "POST", "/guest", "ap.write", `{"on":true,"ssid":"HomeWiFi Guest","passphrase":"welkom-bij-ons-42","window_sec":5}`); code != 200 || out["ok"] != true {
		t.Fatal(code, out)
	}
	if f.asked[0] != "ap.guest.commit robin" || f.args[0] != `{"on":true,"ssid":"HomeWiFi Guest","passphrase":"welkom-bij-ons-42","window_sec":180}` {
		t.Errorf("%v %v", f.asked, f.args)
	}
	_, out := do(h, "GET", "/overview", "ap.access", "")
	if rows, _ := out["guest_join"].([]any); len(rows) < 21 {
		t.Errorf("join code: %v", out["guest_join"])
	}
	if g, _ := out["guest"].(map[string]any); g["ssid"] != "HomeWiFi Guest" {
		t.Errorf("guest: %v", out["guest"])
	}
}

func TestHomesCard(t *testing.T) {
	f := &fakeBroker{list: twoAPs}
	h := serve(t, f)
	_, out := do(h, "GET", "/cards?ids=aps", "ap.access", "")
	c := out["cards"].(map[string]any)["aps"].(map[string]any)
	st := c["status"].(map[string]any)
	if c["level"] != "bad" || c["msg"] != "Attic is not answering" || st["text"] != "Attic is not answering" ||
		st["detail"] != "2 access points, 2 devices on those that answer" {
		t.Errorf("one down: %v", c)
	}
	f.list = strings.Replace(twoAPs, `"online":false`, `"online":true`, 1)
	_, out = do(h, "GET", "/cards?ids=aps", "ap.access", "")
	c = out["cards"].(map[string]any)["aps"].(map[string]any)
	if c["level"] != "good" || c["status"].(map[string]any)["text"] != "2 access points, 2 devices on them" {
		t.Errorf("all up: %v", c)
	}
	f.list = `{"aps":[]}`
	_, out = do(h, "GET", "/cards?ids=aps", "ap.access", "")
	if c := out["cards"].(map[string]any)["aps"].(map[string]any); c["status"].(map[string]any)["text"] != "No access points added" {
		t.Errorf("none: %v", c)
	}
}

/* A MikroTik in the leases (1.218.0) is handed to the broker: by the name
 * a reset one gives, or its hardware address; Home's card hands none. */
func TestMikroTiksInTheLeasesAreHandedOn(t *testing.T) {
	f := &fakeBroker{list: `{"aps":[],"found":[{"mac":"38:32:7a:00:cf:41","address":"192.168.10.102","hostname":"MikroTik"}],
		"offer":{"ssid":"HomeWiFi","from":"panel"}}`}
	dir := t.TempDir()
	leases := filepath.Join(dir, "dnsmasq.leases")
	os.WriteFile(leases, []byte("1999999999 aa:bb:cc:00:00:01 192.168.1.20 iphone *\n"+
		"1999999999 02:11:22:33:44:55 192.168.10.102 MikroTik *\n"+
		"1999999999 48:a9:8a:00:00:09 192.168.10.103 wAP *\n"), 0o644)
	h := routes(log.New(io.Discard, "", 0), leases, f)
	_, out := do(h, "GET", "/overview", "ap.access ap.write", "")
	if f.args[0] != `{"fresh":false,"seen":[{"address":"192.168.10.102","hostname":"MikroTik","mac":"02:11:22:33:44:55"},`+
		`{"address":"192.168.10.103","hostname":"wAP","mac":"48:a9:8a:00:00:09"}]}` {
		t.Errorf("seen: %s", f.args[0])
	}
	if found, _ := out["found"].([]any); len(found) != 1 || out["offer"].(map[string]any)["ssid"] != "HomeWiFi" {
		t.Errorf("page: %v", out)
	}
	do(h, "GET", "/cards?ids=aps", "ap.access", "")
	if f.args[1] != `{"fresh":false}` {
		t.Errorf("Home's card: %s", f.args[1])
	}
	if code, out := do(h, "POST", "/add", "ap.write", `{"address":"192.168.10.102","user":"admin","password":"x","mac":"02:11:22:33:44:55",`+
		`"setup":{"name":"Living room","same":true}}`); code != 200 || out["ok"] != true {
		t.Fatal(code, out)
	}
	if f.args[2] != `{"address":"192.168.10.102","user":"admin","password":"x","mac":"02:11:22:33:44:55","setup":{"name":"Living room","same":true}}` {
		t.Errorf("add: %s", f.args[2])
	}
	do(h, "POST", "/dismiss", "ap.write", `{"mac":"02:11:22:33:44:55"}`)
	do(h, "POST", "/apply", "ap.write", `{"ap":"a1","radio":"*2","width":"20/40/80mhz"}`)
	if f.asked[3] != "ap.dismiss robin" || f.args[4] != `{"ap":"a1","radio":"*2","width":"20/40/80mhz","window_sec":180}` {
		t.Errorf("%v %v", f.asked, f.args)
	}
}
