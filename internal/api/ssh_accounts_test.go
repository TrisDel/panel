package api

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

/* The web tier's half of SSH access (1.93.0), through a real broker server
 * on a socket whose SSH verbs only record what they were asked. What is
 * checked is WHEN this tier asks and WHAT it sends -- above all, which
 * passwords reach the broker and which never do. */

type sshCall struct {
	Verb string
	Args map[string]any
}

type recordingBroker struct {
	mu    sync.Mutex
	calls []sshCall
}

func (b *recordingBroker) record(verb string, raw json.RawMessage) {
	var m map[string]any
	json.Unmarshal(raw, &m)
	b.mu.Lock()
	b.calls = append(b.calls, sshCall{verb, m})
	b.mu.Unlock()
}

func (b *recordingBroker) take() []sshCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.calls
	b.calls = nil
	return c
}

// reconcileProblem, when set, is what the fake reconcile reports.
var reconcileProblem string

func startRecordingBroker(t *testing.T, withSSH bool) (*broker.Client, *recordingBroker) {
	t.Helper()
	rb := &recordingBroker{}
	reg := bserver.NewRegistry()
	if withSSH {
		for _, name := range []string{"core.ssh.reconcile", "core.ssh.password", "core.ssh.keys",
			"core.ssh.adopt", "core.ssh.state"} {
			name := name
			reg.Add(&bserver.Verb{Name: name, Module: "core", Run: func(_ context.Context, req proto.Request) (any, error) {
				rb.record(name, req.Args)
				if name == "core.ssh.reconcile" && reconcileProblem != "" {
					return map[string]any{"ok": false, "problem": reconcileProblem}, nil
				}
				if name == "core.ssh.state" {
					return map[string]any{"accounts": map[string]any{"alice": map[string]any{"linux": true, "managed": true}},
						"machine": map[string]any{"sshd": true, "sudo": true}}, nil
				}
				return map[string]any{"ok": true}, nil
			}})
		}
	}
	dir, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	aud, err := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := bserver.New(bserver.Config{SocketPath: sock, SocketGroup: -1, Registry: reg, Auditor: aud,
		Logger: log.New(io.Discard, "", 0), Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(sock, 5*time.Second)
	// Cleanups run last-first: the client's pooled connections close
	// before the server waits for its connections to end.
	t.Cleanup(func() { client.Close() })
	return client, rb
}

type panelClient struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
	csrf   string
}

func (c *panelClient) do(method, path, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.168.1.20:5000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == "s" {
			c.cookie = ck
		}
	}
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (c *panelClient) signIn(user, pw string) map[string]any {
	c.cookie, c.csrf = nil, ""
	status, out := c.do("POST", "/api/session", `{"username":"`+user+`","password":"`+pw+`"}`)
	if status != 200 {
		c.t.Fatalf("sign-in as %s: %d %v", user, status, out)
	}
	c.csrf, _ = out["csrf"].(string)
	return out
}

func sshPanel(t *testing.T, withSSH bool) (*panelClient, *recordingBroker, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.CreateUser(context.Background(), "root-admin", "", "first password 1", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	client, rb := startRecordingBroker(t, withSSH)
	hub := events.NewHub()
	srv := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, nil), Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	return &panelClient{t: t, h: srv.Handler()}, rb, st
}

// waitFor gives the sign-in's background password call time to arrive.
func waitFor(rb *recordingBroker, verb string) []sshCall {
	deadline := time.Now().Add(2 * time.Second)
	var got []sshCall
	for time.Now().Before(deadline) {
		rb.mu.Lock()
		for _, c := range rb.calls {
			if c.Verb == verb {
				got = append(got, c)
			}
		}
		rb.mu.Unlock()
		if len(got) > 0 {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func passwordsSent(calls []sshCall) []string {
	var out []string
	for _, c := range calls {
		if c.Verb == "core.ssh.password" {
			pw, _ := c.Args["password"].(string)
			out = append(out, c.Args["username"].(string)+"="+pw)
		}
	}
	return out
}

func reconciled(calls []sshCall) map[string]map[string]any {
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Verb == "core.ssh.reconcile" {
			out := map[string]map[string]any{}
			for _, a := range calls[i].Args["accounts"].([]any) {
				m := a.(map[string]any)
				out[m["username"].(string)] = m
			}
			return out
		}
	}
	return nil
}

func TestAnAdministratorsLinuxAccountFollowsThePanel(t *testing.T) {
	c, rb, _ := sshPanel(t, true)
	c.signIn("root-admin", "first password 1")
	time.Sleep(100 * time.Millisecond)
	rb.take()

	// Created as an admin: reconciled with it listed, then its password.
	status, out := c.do("POST", "/api/users", `{"username":"alice","password":"alice pass 1","roles":["admin"]}`)
	if status != 201 {
		t.Fatalf("create: %d %v", status, out)
	}
	id := int(out["id"].(float64))
	calls := rb.take()
	if a := reconciled(calls)["alice"]; a == nil || a["admin"] != true || a["enabled"] != true {
		t.Fatalf("the new admin was not sent to the broker: %v", calls)
	}
	if got := passwordsSent(calls); len(got) != 1 || got[0] != "alice=alice pass 1" {
		t.Errorf("passwords sent on creation: %v", got)
	}

	// An operator: listed, not admin, and its password never sent.
	c.do("POST", "/api/users", `{"username":"olly","password":"olly pass 1","roles":["operator"]}`)
	calls = rb.take()
	if o := reconciled(calls)["olly"]; o == nil || o["admin"] != false {
		t.Errorf("the operator: %v", calls)
	}
	if got := passwordsSent(calls); len(got) != 0 {
		t.Errorf("an operator's password went to the broker: %v", got)
	}

	// Demoted, disabled, deleted: each reconciles.
	for _, step := range []struct{ method, path, body string }{
		{"POST", "/api/users/" + itoa(int64(id)) + "/roles", `{"roles":["operator"]}`},
		{"POST", "/api/users/" + itoa(int64(id)) + "/disabled", `{"disabled":true}`},
		{"DELETE", "/api/users/" + itoa(int64(id)), ""},
	} {
		c.do(step.method, step.path, step.body)
		if reconciled(rb.take()) == nil {
			t.Errorf("%s %s did not reconcile", step.method, step.path)
		}
	}

	// An admin's password reset by another admin is sent.
	_, bob := c.do("POST", "/api/users", `{"username":"bob","password":"bob pass 1","roles":["admin"]}`)
	rb.take()
	c.do("POST", "/api/users/"+itoa(int64(bob["id"].(float64)))+"/password", `{"password":"bob pass 2"}`)
	if got := passwordsSent(rb.take()); len(got) != 1 || got[0] != "bob=bob pass 2" {
		t.Errorf("a reset: %v", got)
	}

	// Signing in sends it only-if-unsynced, in the background.
	c.signIn("bob", "bob pass 2")
	got := waitFor(rb, "core.ssh.password")
	if len(got) != 1 || got[0].Args["only_if_unsynced"] != true {
		t.Errorf("sign-in: %v", got)
	}
	rb.take()

	// Changing one's own password sends the new one.
	c.do("POST", "/api/session/password", `{"current":"bob pass 2","new":"bob pass 3"}`)
	if got := passwordsSent(rb.take()); len(got) != 1 || got[0] != "bob=bob pass 3" {
		t.Errorf("own change: %v", got)
	}
}

func TestThePublishedPasswordNeverReachesTheBroker(t *testing.T) {
	c, rb, st := sshPanel(t, true)
	ctx := context.Background()
	st.CreateUser(ctx, "admin", "", store.PublishedPassword, []string{"admin"})
	st.FlagPasswords(ctx, []string{store.PublishedPassword})
	c.signIn("admin", store.PublishedPassword)
	time.Sleep(200 * time.Millisecond)
	for _, pw := range passwordsSent(rb.take()) {
		t.Errorf("sent to the broker at sign-in: %s", pw)
	}
	// And an administrator setting someone's password to it.
	c.signIn("root-admin", "first password 1")
	time.Sleep(100 * time.Millisecond)
	rb.take()
	users, _ := st.ListUsers(ctx)
	for _, u := range users {
		if u.Username == "root-admin" {
			c.do("POST", "/api/users/"+itoa(u.ID)+"/password", `{"password":"panel"}`)
		}
	}
	for _, pw := range passwordsSent(rb.take()) {
		t.Errorf("sent to the broker on a reset: %s", pw)
	}
}

func TestTheAccountsPageSaysWhenSSHAccountsAreOff(t *testing.T) {
	c, _, st := sshPanel(t, false)
	c.signIn("root-admin", "first password 1")
	users, _ := st.ListUsers(context.Background())
	status, out := c.do("GET", "/api/users/"+itoa(users[0].ID)+"/ssh", "")
	if status != 200 || out["available"] != false || !strings.Contains(out["why"].(string), "ssh_accounts") {
		t.Fatalf("with no SSH verbs: %d %v", status, out)
	}
}

func TestTheAccountsPageShowsSSHState(t *testing.T) {
	c, rb, _ := sshPanel(t, true)
	c.signIn("root-admin", "first password 1")
	_, alice := c.do("POST", "/api/users", `{"username":"alice","password":"alice pass 1","roles":["admin"]}`)
	id := itoa(int64(alice["id"].(float64)))
	status, out := c.do("GET", "/api/users/"+id+"/ssh", "")
	if status != 200 || out["available"] != true || out["account"] == nil {
		t.Fatalf("state: %d %v", status, out)
	}
	rb.take()
	// Another administrator cannot put a key on alice's account.
	if status, _ := c.do("POST", "/api/users/"+id+"/ssh/keys", `{"keys":["ssh-ed25519 AAAA"]}`); status != 403 {
		t.Errorf("root-admin set alice's keys: %d", status)
	}
	if calls := rb.take(); len(calls) != 0 {
		t.Errorf("the broker was asked anyway: %v", calls)
	}
	c.signIn("alice", "alice pass 1")
	time.Sleep(100 * time.Millisecond)
	rb.take()
	status, out = c.do("POST", "/api/users/"+id+"/ssh/keys", `{"keys":["ssh-ed25519 AAAA"]}`)
	if status != 200 {
		t.Fatalf("alice's own keys: %d %v", status, out)
	}
	calls := rb.take()
	if len(calls) != 1 || calls[0].Verb != "core.ssh.keys" || calls[0].Args["username"] != "alice" {
		t.Errorf("keys went to the broker as: %v", calls)
	}
}

// A reconcile the broker could not complete is tried again, not dropped:
// a removal it missed would leave an account open (review, 1.93.0).
func TestAReconcileThatFailedIsTriedAgain(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.CreateUser(context.Background(), "root-admin", "", "first password 1", []string{"admin"})
	client, _ := startRecordingBroker(t, true)
	hub := events.NewHub()
	srv := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, nil), Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})

	reconcileProblem = "the record of the panel's SSH accounts is unreadable"
	defer func() { reconcileProblem = "" }()
	srv.afterAccountChange()
	if !srv.sshDirty() {
		t.Fatal("a reconcile the broker reported a problem with counts as done")
	}
	reconcileProblem = ""
	srv.sshReconcile(context.Background())
	if srv.sshDirty() {
		t.Error("a reconcile that succeeded is still marked for retry")
	}
}
