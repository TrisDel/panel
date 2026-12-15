package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/mikrotik/mikrotiktest"
)

/* The access points' verbs (1.194.0) against a fake MikroTik: set up with
 * the admin login, read, a change kept, one undone by its window, one
 * undone by a broker that restarted, and what is kept on disk. */

type apBench struct {
	t   *testing.T
	dir string
	reg *Registry
	ap  *mikrotiktest.Fake
	cfg APConfig
	s   *apStore
}

func newAPBench(t *testing.T) *apBench {
	b := &apBench{t: t, dir: t.TempDir(), ap: mikrotiktest.New(t)}
	b.cfg = APConfig{StateDir: filepath.Join(b.dir, "ap"), Logger: log.New(io.Discard, "", 0), AnyAddress: true,
		UndoRetry: 20 * time.Millisecond, Fresh: time.Millisecond}
	b.cfg.HTTPPort = uint16(b.ap.HTTPPort())
	b.restart()
	return b
}

func (b *apBench) restart() {
	b.reg = NewRegistry()
	var err error
	if b.s, err = registerAPVerbs(b.reg, b.cfg); err != nil {
		b.t.Fatal(err)
	}
}

func (b *apBench) call(name string, args any) (map[string]any, error) {
	b.t.Helper()
	raw, _ := json.Marshal(args)
	v := find(b.t, b.reg, name)
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			return nil, err
		}
	}
	got, err := v.Run(context.Background(), proto.Request{Args: raw, Actor: proto.Actor{User: "robin"}})
	if err != nil {
		return nil, err
	}
	// As the module reads it: through JSON.
	j, _ := json.Marshal(got)
	var out map[string]any
	json.Unmarshal(j, &out)
	return out, nil
}

func (b *apBench) add() string {
	b.t.Helper()
	out, err := b.call("ap.add", map[string]any{"address": "127.0.0.1:" + strconv.Itoa(b.ap.TLSPort()),
		"user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass})
	if err != nil {
		b.t.Fatal(err)
	}
	return out["id"].(string)
}

type apListed struct {
	APs []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Online  bool   `json:"online"`
		Problem string `json:"problem"`
		Radios  []struct {
			ID, Name, SSID, Passphrase, Band, Frequency string
			Disabled                                    bool
		} `json:"radios"`
		Stations []map[string]any `json:"stations"`
	} `json:"aps"`
	Pending *PendingInfo `json:"pending"`
}

func (b *apBench) list() apListed {
	b.t.Helper()
	out, err := b.call("ap.list", map[string]any{"fresh": true})
	if err != nil {
		b.t.Fatal(err)
	}
	j, _ := json.Marshal(out)
	var l apListed
	json.Unmarshal(j, &l)
	return l
}

func TestAnAccessPointIsSetUpAndReadWithNoAdminPasswordKept(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	l := b.list()
	if len(l.APs) != 1 || l.APs[0].ID != id || !l.APs[0].Online || l.APs[0].Name != "Hallway AP" || len(l.APs[0].Radios) != 2 ||
		len(l.APs[0].Stations) != 2 {
		t.Fatalf("listed: %+v", l)
	}
	raw, _ := os.ReadFile(filepath.Join(b.cfg.StateDir, "aps.json"))
	if strings.Contains(string(raw), mikrotiktest.AdminPass) || !strings.Contains(string(raw), `"user": "panel"`) {
		t.Errorf("the file:\n%s", raw)
	}
	for _, p := range []string{b.cfg.StateDir, filepath.Join(b.cfg.StateDir, "aps.json")} {
		if fi, _ := os.Stat(p); fi == nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v", p, fi)
		}
	}
	// The listing never carries the panel's own login there.
	j, _ := b.call("ap.list", map[string]any{})
	if s, _ := json.Marshal(j); strings.Contains(string(s), "pin") || strings.Contains(string(s), `"pass"`) {
		t.Errorf("the login in the listing: %s", s)
	}
	// Set up again (the AP reset, say): the same AP, a new login.
	if again := b.add(); again != id {
		t.Errorf("set up again as another: %s", again)
	}
	if l := b.list(); len(l.APs) != 1 {
		t.Errorf("%d listed", len(l.APs))
	}
	// Not answering: said, not failed.
	b.ap.With(func() { b.ap.Down = true })
	if l := b.list(); l.APs[0].Online || l.APs[0].Problem == "" {
		t.Errorf("down: %+v", l.APs[0])
	}
	b.ap.With(func() { b.ap.Down = false })
	// Forgotten.
	if _, err := b.call("ap.forget", map[string]any{"id": id}); err != nil {
		t.Fatal(err)
	}
	if l := b.list(); len(l.APs) != 0 {
		t.Errorf("still listed: %+v", l)
	}
}

func TestARefusedSetUpIsSaidAndNothingKept(t *testing.T) {
	b := newAPBench(t)
	_, err := b.call("ap.add", map[string]any{"address": "127.0.0.1:" + strconv.Itoa(b.ap.TLSPort()), "user": "admin", "password": "nope"})
	if err == nil || !strings.Contains(err.Error(), "refused that login") {
		t.Errorf("a wrong password: %v", err)
	}
	for _, a := range []map[string]any{{"address": "ap.lan", "user": "admin", "password": "x"}, {"address": "127.0.0.1:1", "user": "", "password": "x"},
		{"address": "127.0.0.1:1", "user": "ad\nmin", "password": "x"}} {
		if _, err := b.call("ap.add", a); err == nil {
			t.Errorf("taken: %v", a)
		}
	}
	if l := b.list(); len(l.APs) != 0 {
		t.Errorf("listed: %+v", l)
	}
	// Outside a test, an address is an address: no name, no loopback.
	if _, _, err := (&apStore{}).parse("127.0.0.1"); err == nil {
		t.Error("loopback taken")
	}
}

func TestAChangeWaitsAndIsKept(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	r := b.list().APs[0].Radios[0]
	out, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "ssid": "Thuis", "passphrase": "nieuw wachtwoord",
		"channel": 2412, "window_sec": 60})
	if err != nil || out["ok"] != true {
		t.Fatalf("%v %v", out, err)
	}
	if row := b.ap.Row("/interface/wifi", "wifi1"); row["configuration.ssid"] != "Thuis" || row["channel.frequency"] != "2412" {
		t.Errorf("on the AP: %v", row)
	}
	l := b.list()
	if l.Pending == nil || l.Pending.Remaining < 55 || !strings.Contains(l.Pending.Scope, "wifi1") {
		t.Fatalf("pending: %+v", l.Pending)
	}
	// One at a time.
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "ssid": "Again"}); err == nil {
		t.Error("a second change while one waits")
	}
	if _, err := b.call("ap.forget", map[string]any{"id": id}); err == nil {
		t.Error("forgotten while its change waits")
	}
	if _, err := b.call("ap.wifi.confirm", map[string]any{"token": "wrong"}); err == nil {
		t.Error("kept with another token")
	}
	if _, err := b.call("ap.wifi.confirm", map[string]any{"token": l.Pending.Token}); err != nil {
		t.Fatal(err)
	}
	if b.list().Pending != nil {
		t.Error("still pending")
	}
	if _, err := os.Stat(filepath.Join(b.cfg.StateDir, "pending.json")); err == nil {
		t.Error("the change's record left behind")
	}
	if row := b.ap.Row("/interface/wifi", "wifi1"); row["configuration.ssid"] != "Thuis" {
		t.Errorf("kept: %v", row)
	}
	// Nothing different: nothing done, and said.
	out, _ = b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "ssid": "Thuis"})
	if out["ok"] != false || b.list().Pending != nil {
		t.Errorf("a change of nothing: %v", out)
	}
}

func TestAChangeNotKeptGoesBack(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	r := b.list().APs[0].Radios[1] // its settings from profiles
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "ssid": "Upstairs", "on": false, "window_sec": 15}); err != nil {
		t.Fatal(err)
	}
	if row := b.ap.Row("/interface/wifi", "wifi2"); row["configuration.ssid"] != "Upstairs" || row["disabled"] != "true" {
		t.Fatalf("changed: %v", row)
	}
	// The window, shortened: as the timer does it.
	l := b.list()
	store := b.s
	store.expire(l.Pending.Token)
	waitFor(t, func() bool { _, has := b.ap.Row("/interface/wifi", "wifi2")["configuration.ssid"]; return !has })
	row := b.ap.Row("/interface/wifi", "wifi2")
	if row["disabled"] != "false" {
		t.Errorf("not switched back on: %v", row)
	}
	if got := b.list().APs[0].Radios[1]; got.SSID != "Home-5" {
		t.Errorf("its profile's name again: %+v", got)
	}
}

func TestARestartedBrokerUndoesAChangeWhoseWindowPassed(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	r := b.list().APs[0].Radios[0]
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "passphrase": "temporary pass"}); err != nil {
		t.Fatal(err)
	}
	// The record says its deadline has passed: the broker was down through it.
	p := filepath.Join(b.cfg.StateDir, "pending.json")
	raw, _ := os.ReadFile(p)
	var rec apPending
	json.Unmarshal(raw, &rec)
	if strings.Contains(string(raw), "temporary pass") || rec.Undo[0].Value != "correct horse" {
		t.Errorf("the record keeps what undoes it, not the change: %s", raw)
	}
	b.s.mu.Lock()
	b.s.timer.Stop()
	b.s.mu.Unlock()
	rec.Deadline = time.Now().Add(-time.Minute)
	writeJSON0600(p, rec)
	b.restart()
	waitFor(t, func() bool { return b.ap.Row("/interface/wifi", "wifi1")["security.passphrase"] == "correct horse" })
	if b.list().Pending != nil {
		t.Error("still pending")
	}
	// One still in its window waits again.
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "passphrase": "temporary pass"}); err != nil {
		t.Fatal(err)
	}
	b.s.mu.Lock()
	b.s.timer.Stop()
	b.s.mu.Unlock()
	b.restart()
	l := b.list()
	if l.Pending == nil || l.Pending.Remaining < 170 {
		t.Fatalf("not waiting again: %+v", l.Pending)
	}
	if _, err := b.call("ap.wifi.rollback", map[string]any{"token": l.Pending.Token}); err != nil {
		t.Fatal(err)
	}
	if b.ap.Row("/interface/wifi", "wifi1")["security.passphrase"] != "correct horse" {
		t.Error("not undone")
	}
}

func TestARefusedChangeIsPutBackAndSaid(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	r := b.list().APs[0].Radios[1]
	out, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "ssid": "Upstairs", "channel": 5260})
	if err != nil || out["ok"] != false || !strings.Contains(out["problem"].(string), "not allowed in this country") {
		t.Fatalf("%v %v", out, err)
	}
	if _, has := b.ap.Row("/interface/wifi", "wifi2")["configuration.ssid"]; has {
		t.Error("half a change left")
	}
	if b.list().Pending != nil {
		t.Error("a refused change waits")
	}
	for _, a := range []map[string]any{
		{"ap": id, "radio": r.ID, "passphrase": "short"},
		{"ap": id, "radio": r.ID, "channel": 2411},
		{"ap": id, "radio": "wifi2", "ssid": "x"},
		{"ap": "../x", "radio": r.ID, "ssid": "x"},
		{"ap": id, "radio": r.ID},
		{"ap": id, "radio": r.ID, "ssid": "x", "window_sec": 5},
	} {
		if _, err := b.call("ap.wifi.commit", a); err == nil {
			t.Errorf("taken: %v", a)
		}
	}
	// A 2.4 GHz channel on the 5 GHz radio.
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": r.ID, "channel": 2412}); err == nil {
		t.Error("another band's channel taken")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it did not happen")
}
