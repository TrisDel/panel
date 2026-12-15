package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"panel/internal/acme/acmetest"
	"panel/internal/fleet"
	"panel/internal/relay"
	"panel/internal/sandbox"
)

func newTestRelayd(t *testing.T) (*relayd, *acmetest.CA, string) {
	t.Helper()
	ca := acmetest.NewCA(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "token"), []byte("tok\n"), 0o600)
	confPath := filepath.Join(dir, "relay.conf")
	os.WriteFile(confPath, []byte("name = relay.example.com\naddress = 203.0.113.7\naddress6 = 2001:db8::7\n"+
		"cloudflare_token_file = "+filepath.Join(dir, "token")+"\nstate_dir = "+filepath.Join(dir, "state")+"\n"+
		"acme_directory = "+ca.Directory()+"\ncloudflare_api = "+acmetest.Cloudflare(t, ca)+"\n"), 0o600)
	cfg, err := readConfig(confPath)
	if err != nil {
		t.Fatal(err)
	}
	d, err := newRelayd(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	d.cf.Visible = func(context.Context, string, string) error { return nil }
	d.poll = time.Millisecond
	return d, ca, confPath
}

/* Starting: the relay's own name pointed at this machine, both ways, and
 * its certificate asked for and kept; started again, kept, not asked for
 * again (decisions 235, 236, 242). */
func TestTheRelayNamesItselfAndGetsItsCertificate(t *testing.T) {
	d, ca, _ := newTestRelayd(t)
	if err := d.start(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(ca.Requests(), "\n"))
	}
	if ca.Address("A relay.example.com") != "203.0.113.7" || ca.Address("AAAA relay.example.com") != "2001:db8::7" {
		t.Errorf("its records: %q %q", ca.Address("A relay.example.com"), ca.Address("AAAA relay.example.com"))
	}
	c, err := d.certificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	if leaf.DNSNames[0] != "relay.example.com" {
		t.Errorf("the certificate is for %v", leaf.DNSNames)
	}
	for _, f := range []string{"account.key", "key.pem", "cert.pem"} {
		if fi, err := os.Stat(d.path(f)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", f, err)
		}
	}
	asked := len(ca.Requests())
	again, _, _ := newTestRelayd(t)
	again.cfg, again.cf = d.cfg, d.cf
	if err := again.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ca.Requests()) != asked {
		t.Error("asked again for a certificate it has")
	}
	if again.due() {
		t.Error("due when it was just issued")
	}
	again.now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
	if !again.due() {
		t.Error("not due within thirty days of its end")
	}
}

/* A panel's name pointed and taken away, both ways; a record that is
 * somebody else's is neither replaced nor taken away (decision 242). */
func TestAPanelsNameIsPointedAndTakenAway(t *testing.T) {
	d, ca, _ := newTestRelayd(t)
	ctx := context.Background()
	if err := d.Point(ctx, "home.example.com"); err != nil {
		t.Fatal(err)
	}
	if ca.Address("A home.example.com") != "203.0.113.7" || ca.Address("AAAA home.example.com") != "2001:db8::7" {
		t.Error("not pointed")
	}
	if err := d.Point(ctx, "home.example.com"); err != nil {
		t.Errorf("pointed again: %v", err)
	}
	if err := d.Unpoint(ctx, "home.example.com"); err != nil {
		t.Fatal(err)
	}
	if ca.Address("A home.example.com") != "" || ca.Address("AAAA home.example.com") != "" {
		t.Error("not taken away")
	}
	// Somebody's own record.
	cfg := d.cfg
	cfg.Address, cfg.Address6 = "198.51.100.9", ""
	other := &relayd{cfg: cfg, cf: d.cf, logger: d.logger, store: d.store}
	other.Point(ctx, "office.example.com")
	if err := d.Point(ctx, "office.example.com"); err == nil || !strings.Contains(err.Error(), "198.51.100.9") {
		t.Errorf("over somebody's record: %v", err)
	}
	if ca.Address("AAAA office.example.com") != "" {
		t.Error("half pointed")
	}
	d.Unpoint(ctx, "office.example.com")
	if ca.Address("A office.example.com") != "198.51.100.9" {
		t.Error("somebody's record was taken away")
	}
	// Somebody's IPv6 record only: the IPv4 one made is taken back.
	d.cf.SetAddress(ctx, "shop.example.com", "AAAA", "2001:db8::99")
	if err := d.Point(ctx, "shop.example.com"); err == nil {
		t.Error("pointed over somebody's IPv6 record")
	}
	if ca.Address("A shop.example.com") != "" {
		t.Error("left half pointed")
	}
}

// do runs a command with answer as what it reads.
func do(t *testing.T, confPath, answer string, args ...string) (string, error) {
	t.Helper()
	was := stdin
	stdin = strings.NewReader(answer)
	defer func() { stdin = was }()
	var out bytes.Buffer
	err := run(append([]string{"-f", confPath}, args...), &out, log.New(io.Discard, "", 0))
	return out.String(), err
}

// codeIn is the code a `panel-relay code` printed.
func codeIn(t *testing.T, out string) string {
	t.Helper()
	at := strings.Index(out, "relay.example.com/")
	if at < 0 {
		t.Fatalf("no code: %q", out)
	}
	return strings.TrimSpace(out[at+len("relay.example.com/"):])
}

// rows is a table's lines, each as its fields.
func rows(out string) [][]string {
	var r [][]string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			r = append(r, f)
		}
	}
	return r
}

/* The commands: a code to join with, the list with who is here now, a
 * panel taken away with its record. */
func TestTheCommands(t *testing.T) {
	d, ca, confPath := newTestRelayd(t)
	out, err := do(t, confPath, "", "code")
	if err != nil || !strings.Contains(out, "one panel of group default, usable") || !strings.Contains(out, "    relay.example.com/") {
		t.Fatalf("code: %q %v", out, err)
	}
	if _, err := d.store.Join(codeIn(t, out), "fp1", "home.example.com"); err != nil {
		t.Fatal(err)
	}
	d.store.SetOutside("fp1", true)
	d.Point(context.Background(), "home.example.com")
	day := time.Now().Format("2 Jan 2006")
	want := func(now, outside string) {
		t.Helper()
		out, err := do(t, confPath, "", "list")
		r := rows(out)
		if err != nil || len(r) < 2 || strings.Join(r[0], " ") != "NAME GROUP JOINED NOW OUTSIDE" ||
			strings.Join(r[1], " ") != "home.example.com default "+day+" "+now+" "+outside {
			t.Errorf("list: %q %v", out, err)
		}
		if note := strings.Contains(out, "has not said who is connected"); note != (now == "?") {
			t.Errorf("the note, with %s: %q", now, out)
		}
	}
	want("?", "on")
	d.store.WriteNow([]string{"home.example.com"})
	want("connected", "on")
	d.store.WriteNow(nil)
	want("away", "on")
	// Said three minutes ago: no longer believed, whoever it said.
	d.store.WriteNow([]string{"home.example.com"})
	var buf bytes.Buffer
	listCmd(d.store, "", &buf, time.Now().Add(nowStale+time.Second))
	if r := rows(buf.String()); r[1][5] != "?" {
		t.Errorf("an old now.json believed: %q", buf.String())
	}
	buf.Reset()
	listCmd(d.store, "", &buf, time.Now().Add(nowStale-time.Second))
	if r := rows(buf.String()); r[1][5] != "connected" {
		t.Errorf("a fresh now.json not believed: %q", buf.String())
	}
	if out, err := do(t, confPath, "", "remove", "Home.Example.com"); err != nil || !strings.Contains(out, "home.example.com was taken away") {
		t.Fatalf("remove: %q %v", out, err)
	}
	if _, ok := d.store.ByName("home.example.com"); ok || ca.Address("A home.example.com") != "" {
		t.Error("not removed, or its record left")
	}
	if _, err := do(t, confPath, "", "remove", "home.example.com"); err == nil {
		t.Error("removed twice")
	}
	/* One not reached from outside has no record to take away: Cloudflare
	 * is not asked, so its token need not even be readable. */
	out, _ = do(t, confPath, "", "code")
	d.store.Join(codeIn(t, out), "fp2", "office.example.com")
	os.Rename(d.cfg.TokenFile, d.cfg.TokenFile+".away")
	if out, err := do(t, confPath, "", "remove", "office.example.com"); err != nil || strings.Contains(out, "could not") {
		t.Errorf("removed without a record: %q %v", out, err)
	}
	os.Rename(d.cfg.TokenFile+".away", d.cfg.TokenFile)
	if _, err := do(t, confPath, "", "remove"); err == nil {
		t.Error("removed nothing said")
	}
	if out, _ := do(t, confPath, "", "list"); !strings.Contains(out, "No panel has joined") {
		t.Errorf("empty list: %q", out)
	}
	if _, err := do(t, confPath, "", "frobnicate"); err == nil || !strings.Contains(err.Error(), "group, domain") {
		t.Errorf("a command that is not one: %v", err)
	}
	if out, err := do(t, confPath, "", "version"); err != nil || !strings.HasPrefix(out, "panel-relay ") {
		t.Errorf("version: %q", out)
	}
}

/* Groups (decision 282): made, listed, a code for one, its panels listed
 * apart, and taken away with its panels and their records -- asked first. */
func TestGroups(t *testing.T) {
	d, ca, confPath := newTestRelayd(t)
	if out, _ := do(t, confPath, "", "group", "list"); !strings.Contains(out, "No group yet") {
		t.Errorf("no groups: %q", out)
	}
	if _, err := do(t, confPath, "", "group", "add", "Smith"); err == nil {
		t.Error("a group named with a capital")
	}
	if _, err := do(t, confPath, "", "group", "add"); err == nil {
		t.Error("a group with no name")
	}
	if out, err := do(t, confPath, "", "group", "add", "smith", "The", "Smiths"); err != nil || !strings.Contains(out, "panel-relay code smith") {
		t.Fatalf("group add: %q %v", out, err)
	}
	if _, err := do(t, confPath, "", "group", "add", "smith"); err == nil {
		t.Error("made twice")
	}
	if _, err := do(t, confPath, "", "code", "jones"); err == nil || !strings.Contains(err.Error(), "group add jones") {
		t.Errorf("a code for no group: %v", err)
	}
	out, err := do(t, confPath, "", "code", "smith")
	if err != nil || !strings.Contains(out, "of group smith (The Smiths), usable") {
		t.Fatalf("code smith: %q %v", out, err)
	}
	if _, err := d.store.Join(codeIn(t, out), "fp1", "home.example.com"); err != nil {
		t.Fatal(err)
	}
	out, _ = do(t, confPath, "", "code", "smith")
	do(t, confPath, "", "code")
	out, _ = do(t, confPath, "", "group", "list")
	if r := rows(out); len(r) != 3 || strings.Join(r[0], " ") != "GROUP TITLE PANELS CODES WAITING" ||
		strings.Join(r[1], " ") != "default 0 1" || strings.Join(r[2], " ") != "smith The Smiths 1 1" {
		t.Errorf("group list: %q", out)
	}
	other, _ := do(t, confPath, "", "code")
	d.store.Join(codeIn(t, other), "fp2", "office.example.com")
	out, _ = do(t, confPath, "", "list", "smith")
	if r := rows(out); len(r) != 3 || r[1][0] != "home.example.com" {
		t.Errorf("list smith: %q", out)
	}
	if _, err := do(t, confPath, "", "list", "jones"); err == nil {
		t.Error("listed a group that is not there")
	}
	do(t, confPath, "", "group", "add", "empty")
	if out, _ := do(t, confPath, "", "list", "empty"); !strings.Contains(out, "No panel of group empty has joined") || !strings.Contains(out, "panel-relay code empty") {
		t.Errorf("an empty group's list: %q", out)
	}

	d.store.SetOutside("fp1", true)
	d.Point(context.Background(), "home.example.com")
	for _, no := range []string{"", "n\n", "no\n", "nope\n"} {
		out, err := do(t, confPath, no, "group", "remove", "smith")
		if err != nil || !strings.Contains(out, "Take away group smith and its 1 panel: home.example.com? [y/N]") || !strings.Contains(out, "Nothing was taken away") {
			t.Errorf("%q: %q %v", no, out, err)
		}
	}
	if _, ok := d.store.ByName("home.example.com"); !ok {
		t.Fatal("taken away when not said yes")
	}
	out, err = do(t, confPath, "Yes\n", "group", "remove", "smith")
	if err != nil || !strings.Contains(out, "Group smith was taken away, with its 1 panel;") {
		t.Errorf("group remove: %q %v", out, err)
	}
	if _, ok := d.store.ByName("home.example.com"); ok || ca.Address("A home.example.com") != "" {
		t.Error("its panel, or its record, left")
	}
	if _, ok := d.store.ByName("office.example.com"); !ok {
		t.Error("another group's panel taken away")
	}
	if _, err := do(t, confPath, "y\n", "group", "remove", "smith"); err == nil {
		t.Error("removed twice")
	}
	if out, err := do(t, confPath, "", "group", "remove", "empty", "--yes"); err != nil || !strings.Contains(out, "Group empty was taken away, with its 0 panels") || strings.Contains(out, "[y/N]") {
		t.Errorf("--yes: %q %v", out, err)
	}
	do(t, confPath, "", "group", "add", "solo")
	if out, err := do(t, confPath, "y\n", "group", "remove", "solo"); err != nil || !strings.Contains(out, "Take away group solo? [y/N]") {
		t.Errorf("an empty group asked: %q %v", out, err)
	}
	for _, args := range [][]string{{"group"}, {"group", "frob"}, {"group", "remove"}} {
		if _, err := do(t, confPath, "", args...); err == nil {
			t.Errorf("%v", args)
		}
	}
	if panels(2) != "2 panels" || panels(1) != "1 panel" {
		t.Error("panels")
	}
}

/* outside off holds a panel's From outside off, its record taken away;
 * outside on lets the panel switch it on again (decision 284). */
func TestOutsideHeld(t *testing.T) {
	d, ca, confPath := newTestRelayd(t)
	out, _ := do(t, confPath, "", "code")
	d.store.Join(codeIn(t, out), "fp1", "home.example.com")
	d.store.SetOutside("fp1", true)
	d.Point(context.Background(), "home.example.com")
	out, err := do(t, confPath, "", "outside", "off", "Home.example.com")
	if err != nil || !strings.Contains(out, "stays off until: panel-relay outside on home.example.com") {
		t.Fatalf("outside off: %q %v", out, err)
	}
	if p, _ := d.store.ByName("home.example.com"); !p.Held || p.Outside || ca.Address("A home.example.com") != "" {
		t.Errorf("not held, or still pointed: %+v", p)
	}
	if out, _ := do(t, confPath, "", "list"); rows(out)[1][6] != "held" {
		t.Errorf("list: %q", out)
	}
	out, err = do(t, confPath, "", "outside", "on", "home.example.com")
	if err != nil || !strings.Contains(out, "may switch From outside on again") {
		t.Fatalf("outside on: %q %v", out, err)
	}
	if p, _ := d.store.ByName("home.example.com"); p.Held || p.Outside {
		t.Errorf("on: %+v", p)
	}
	if out, _ := do(t, confPath, "", "list"); rows(out)[1][6] != "off" {
		t.Errorf("list: %q", out)
	}
	for _, args := range [][]string{{"outside"}, {"outside", "off"}, {"outside", "maybe", "home.example.com"}, {"outside", "off", "nobody.example.com"}} {
		if _, err := do(t, confPath, "", args...); err == nil {
			t.Errorf("%v", args)
		}
	}
}

/* A domain with its own token (decision 283): kept only when the token
 * sees it, and used for the names in it; a name in no domain the relay
 * has a token for says what to do. */
func TestDomains(t *testing.T) {
	d, ca, confPath := newTestRelayd(t)
	if out, _ := do(t, confPath, "", "domain", "list"); !strings.Contains(out, "No domain has a token of its own") {
		t.Errorf("none: %q", out)
	}
	if err := d.Point(context.Background(), "home.smith.nl"); err == nil || !strings.Contains(err.Error(), "panel-relay domain add smith.nl") {
		t.Errorf("no token for it: %v", err)
	}
	for _, bad := range []string{"tok\n", "wrong\n", ""} {
		if _, err := do(t, confPath, bad, "domain", "add", "smith.nl"); err == nil {
			t.Errorf("kept %q", bad)
		}
	}
	if ds, _ := d.store.Domains(); len(ds) != 0 {
		t.Errorf("kept: %v", ds)
	}
	out, err := do(t, confPath, "tok2\n", "domain", "add", "Smith.NL")
	if err != nil || !strings.Contains(out, "A Cloudflare token for smith.nl") || !strings.Contains(out, "names in smith.nl with this token") {
		t.Fatalf("domain add: %q %v", out, err)
	}
	if out, _ := do(t, confPath, "", "domain", "list"); out != "smith.nl\n" {
		t.Errorf("list: %q", out)
	}
	if err := d.Point(context.Background(), "home.smith.nl"); err != nil || ca.Address("A home.smith.nl") != "203.0.113.7" {
		t.Errorf("pointed with its token: %v", err)
	}
	if err := d.Point(context.Background(), "home.example.com"); err != nil {
		t.Errorf("the token in relay.conf: %v", err)
	}
	if err := d.Unpoint(context.Background(), "home.smith.nl"); err != nil || ca.Address("A home.smith.nl") != "" {
		t.Errorf("unpointed with its token: %v", err)
	}
	if out, err := do(t, confPath, "", "domain", "remove", "smith.nl"); err != nil || !strings.Contains(out, "smith.nl is forgotten") {
		t.Errorf("remove: %q %v", out, err)
	}
	if _, err := do(t, confPath, "", "domain", "remove", "smith.nl"); err == nil {
		t.Error("removed twice")
	}
	// Not a domain: refused before a token is asked for.
	if out, err := do(t, confPath, "tok2\n", "domain", "add", "nodots"); err == nil || !strings.Contains(err.Error(), "which domain") || out != "" {
		t.Errorf("nodots: %q %v", out, err)
	}
	if _, err := do(t, confPath, "\n", "domain", "add", "smith.nl"); err == nil || !strings.Contains(err.Error(), "no token was given") {
		t.Errorf("no token: %v", err)
	}
	for _, args := range [][]string{{"domain"}, {"domain", "add"}, {"domain", "remove"}} {
		if _, err := do(t, confPath, "tok2\n", args...); err == nil {
			t.Errorf("%v", args)
		}
	}
	// Another error than a zone not seen is said as it is.
	if e := errors.New("Invalid API Token"); noZone("a.b.c", e) != e || noZone("a.b.c", nil) != nil {
		t.Error("noZone changed another error")
	}
}

// A configuration missing what the relay needs says what.
func TestTheConfigurationIsChecked(t *testing.T) {
	dir := t.TempDir()
	for body, want := range map[string]string{
		"address = 203.0.113.7\n":                                                "name is the relay's own name",
		"name = relay.example.com\n":                                             "public IPv4",
		"name = relay.example.com\naddress = 2001:db8::1\n":                      "public IPv4",
		"name = relay.example.com\naddress = 203.0.113.7\naddress6 = 10.0.0.1\n": "not an IPv6",
	} {
		p := filepath.Join(dir, "c")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := readConfig(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// Written by root, the state is the relay's user's: the directory's owner.
func TestTheStateStaysTheRelaysWhenRootWritesIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	d, _, confPath := newTestRelayd(t)
	os.MkdirAll(d.cfg.StateDir, 0o700)
	os.Chown(d.cfg.StateDir, 65534, 65534)
	if err := run([]string{"-f", confPath, "code"}, io.Discard, d.logger); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"state.json", "state.lock"} {
		fi, err := os.Stat(filepath.Join(d.cfg.StateDir, f))
		if err != nil || fi.Sys().(*syscall.Stat_t).Uid != 65534 {
			t.Errorf("%s is not the relay's", f)
		}
	}
}

/* The relay as it runs on the VPS: built as it ships, without cgo, and
 * confined -- and still able to read its configuration and certificate,
 * write its state when a panel joins, and answer. A path the sandbox
 * leaves out fails here rather than on the VPS. */
func TestTheConfinedRelayServes(t *testing.T) {
	if !sandboxAvailable() {
		t.Skip("no Landlock in this kernel")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "panel-relay")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	ca := acmetest.NewCA(t)
	cfAPI := acmetest.Cloudflare(t, ca)
	pool, relayCert, relayKey := testCertificate(t, "relay.example.com")
	etc, state := filepath.Join(dir, "etc"), filepath.Join(dir, "state")
	os.MkdirAll(etc, 0o750)
	os.MkdirAll(state, 0o700)
	os.WriteFile(filepath.Join(state, "cert.pem"), relayCert, 0o600)
	os.WriteFile(filepath.Join(state, "key.pem"), relayKey, 0o600)
	os.WriteFile(filepath.Join(etc, "cloudflare.token"), []byte("tok\n"), 0o600)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	confPath := filepath.Join(etc, "relay.conf")
	os.WriteFile(confPath, []byte("name = relay.example.com\naddress = 203.0.113.7\n"+
		"cloudflare_token_file = "+filepath.Join(etc, "cloudflare.token")+"\nstate_dir = "+state+"\n"+
		"listen = "+addr+"\nacme_directory = "+ca.Directory()+"\ncloudflare_api = "+cfAPI+"\n"), 0o600)
	var out bytes.Buffer
	if err := run([]string{"-f", confPath, "code"}, &out, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	code := strings.TrimSpace(out.String()[strings.Index(out.String(), "relay.example.com/")+len("relay.example.com/"):])

	var logs syncBuffer
	cmd := exec.Command(bin, "-f", confPath, "serve")
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatalf("it did not listen:\n%s", logs.String())
		}
	}
	id, _ := fleet.LoadOrCreate(t.TempDir())
	cl := &relay.Client{Relay: "relay.example.com", Identity: id.Cert, Roots: pool,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}
	ctx := context.Background()
	if err := cl.Join(ctx, code, "home.example.com"); err != nil {
		t.Fatalf("joining the confined relay: %v\n%s", err, logs.String())
	}
	if _, err := cl.Panels(ctx); err != nil {
		t.Fatalf("asking it: %v\n%s", err, logs.String())
	}
	if !strings.Contains(logs.String(), "sandbox: landlock") || strings.Contains(logs.String(), "WARNING") {
		t.Errorf("not confined, or said something was wrong:\n%s", logs.String())
	}
	if ca.Address("A relay.example.com") != "203.0.113.7" {
		t.Error("it did not point its own name")
	}
}

// testCertificate is a CA, and a certificate it signed for name, as PEM.
func testCertificate(t *testing.T, name string) (*x509.CertPool, []byte, []byte) {
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(100 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	caCert, _ := x509.ParseCertificate(caDER)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	return pool, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func sandboxAvailable() bool { return sandbox.Available() }

/* A first try whose record is not seen in time (1.151.2, the operator's
 * VPS): the record is taken away, the relay waits and tries again rather
 * than exiting, and the second try -- given the same value by the CA --
 * gets the certificate, leaving no record behind. */
func TestTheRelayTriesAgainAndLeavesNoRecord(t *testing.T) {
	d, ca, _ := newTestRelayd(t)
	var logs syncBuffer
	d.logger = log.New(&logs, "", 0)
	tries := 0
	d.cf.Visible = func(context.Context, string, string) error {
		if tries++; tries == 1 {
			return errors.New("the record did not show in three minutes")
		}
		return nil
	}
	if !d.startUntil(context.Background(), 10*time.Millisecond) {
		t.Fatal("gave up")
	}
	if _, err := d.certificate(nil); err != nil {
		t.Error("no certificate after trying again")
	}
	if !strings.Contains(logs.String(), "trying again in 10ms") {
		t.Errorf("not said:\n%s", logs.String())
	}
	if n := ca.TXTCount("_acme-challenge.relay.example.com"); n != 0 {
		t.Errorf("%d challenge records left", n)
	}
	// Ended while waiting: false, not stuck.
	d2, _, _ := newTestRelayd(t)
	d2.cf.Visible = func(context.Context, string, string) error { return errors.New("never") }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if d2.startUntil(ctx, time.Hour) {
		t.Error("said it started")
	}
}

/* A record made by hand beforehand (1.152.0, the operator's relay): used
 * if it says this machine, and refused if Cloudflare proxies it -- the
 * TLS would end at Cloudflare, not here. */
func TestARecordMadeByHandIsUsedUnlessProxied(t *testing.T) {
	d, ca, _ := newTestRelayd(t)
	byHand := func(name string, proxied bool) {
		body := fmt.Sprintf(`{"type":"A","name":%q,"content":"203.0.113.7","proxied":%v,"comment":"by hand"}`, name, proxied)
		req, _ := http.NewRequest("POST", d.cf.API+"/zones/z1/dns_records", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	ctx := context.Background()
	byHand("plain.example.com", false)
	if err := d.cf.SetAddress(ctx, "plain.example.com", "A", "203.0.113.7"); err != nil {
		t.Errorf("one made by hand, DNS only: %v", err)
	}
	byHand("orange.example.com", true)
	if err := d.cf.SetAddress(ctx, "orange.example.com", "A", "203.0.113.7"); err == nil || !strings.Contains(err.Error(), "orange cloud") {
		t.Errorf("one proxied: %v", err)
	}
	_ = ca
}
