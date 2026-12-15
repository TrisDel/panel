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
)

/* The second door (1.135.2, decisions 186-187): whatever the broker
 * answers, nothing this module sends a page carries the tunnel's private
 * key or a peer's preshared key -- in a model or in a rendered file. A
 * broker that still sent them is played here; a new peer's configuration
 * for its device passes as it is. */
func TestNoAnswerCarriesAKey(t *testing.T) {
	const priv, psk = "SECRETprivSECRETprivSECRETprivSECRETpriv000=", "SECRETpskSECRETpskSECRETpskSECRETpsk0000000="
	leaky := map[string]any{
		"ok": true,
		"model": map[string]any{"interface": "wg0", "private_key": priv, "public_key": "pub",
			"peers": []any{map[string]any{"public_key": "p1", "preshared_key": psk}}},
		"body": "[Interface]\nPrivateKey = " + priv + "\n\n[Peer]\nPublicKey = p1\nPresharedKey = " + psk + "\n",
	}
	reg := bserver.NewRegistry()
	for _, name := range []string{"vpn.conf.create", "vpn.conf.import", "vpn.conf.render", "vpn.peer.set", "vpn.conf.model"} {
		reg.Add(&bserver.Verb{Name: name, Module: "vpn", Summary: "stand-in",
			Run: func(ctx context.Context, req proto.Request) (any, error) { return leaky, nil }})
	}
	for _, name := range []string{"vpn.state", "vpn.conf.pending"} {
		reg.Add(&bserver.Verb{Name: name, Module: "vpn", Summary: "stand-in",
			Run: func(ctx context.Context, req proto.Request) (any, error) { return map[string]any{}, nil }})
	}
	reg.Add(&bserver.Verb{Name: "vpn.peer.create", Module: "vpn", Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"ok": true, "config": "[Interface]\nPrivateKey = DEVICEKEY\n"}, nil
		}})
	dir, _ := os.MkdirTemp("", "vpnb")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "vpn"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	brk := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { brk.Close() })
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	h := routes(log.New(io.Discard, "", 0), brk, nil, stop)

	ask := func(method, path, body string) string {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Panel-Grants", "**")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for _, path := range []string{"/create", "/import", "/render", "/peers/set"} {
		got := ask("POST", path, `{}`)
		if strings.Contains(got, "SECRET") || strings.Contains(got, "private_key") || strings.Contains(got, "preshared_key") {
			t.Errorf("%s hands a page a key: %s", path, got)
		}
		var out map[string]any
		json.Unmarshal([]byte(got), &out)
		if b, _ := out["body"].(string); !strings.Contains(b, "PrivateKey = (kept on the panel)") || !strings.Contains(b, "PublicKey = p1") {
			t.Errorf("%s: the file, redacted: %q", path, b)
		}
	}
	if got := ask("GET", "/overview", ""); strings.Contains(got, "SECRET") || !strings.Contains(got, `"public_key":"p1"`) {
		t.Errorf("/overview: %s", got)
	}
	if got := ask("POST", "/peers", `{}`); !strings.Contains(got, "DEVICEKEY") || !strings.Contains(got, `"config_qr":["1111111`) {
		t.Errorf("a new device's own configuration was taken apart, or has no QR code: %s", got)
	}
}
