package main

import (
	"context"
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

/* Encrypted DNS through this daemon (1.127.2): its status is a GET, which
 * has no body -- forwarded with no arguments, not refused as "Expected a
 * JSON object" (the operator's router refused it every ten seconds, so
 * the settings never learned it was installed); and the install, with a
 * body or none. */
func TestEncryptedDNSRoutes(t *testing.T) {
	reg := bserver.NewRegistry()
	installs := 0
	reg.Add(&bserver.Verb{Name: "dns.encrypted.status", Module: "dns",
		Run: func(context.Context, proto.Request) (any, error) {
			return map[string]any{"installed": true, "on": false}, nil
		}})
	reg.Add(&bserver.Verb{Name: "dns.encrypted.install", Module: "dns", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			installs++
			return map[string]any{"ok": true}, nil
		}})
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "dns"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })
	h := routes(log.New(io.Discard, "", 0), filepath.Join(dir, "dnsmasq.log"), filepath.Join(dir, "unbound.log"), filepath.Join(dir, "leases"), client)

	do := func(method, path, body string) (int, string) {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("X-Panel-Grants", "dns.access dns.conf.write")
		req.Header.Set("X-Panel-User", "robin")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if code, body := do(http.MethodGet, "/encrypted", ""); code != 200 || !strings.Contains(body, `"installed":true`) {
		t.Errorf("GET /encrypted: %d %s", code, body)
	}
	for _, body := range []string{"", "{}"} {
		if code, out := do(http.MethodPost, "/encrypted/install", body); code != 200 || !strings.Contains(out, `"ok":true`) {
			t.Errorf("POST /encrypted/install with %q: %d %s", body, code, out)
		}
	}
	if installs != 2 {
		t.Errorf("installed %d times", installs)
	}
	if code, _ := do(http.MethodPost, "/encrypted/install", "not json"); code != 400 {
		t.Errorf("a body that is not JSON: %d", code)
	}
}
