package installer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/dohproxy"
)

/* Encrypted DNS set up (1.127.0): refused without the package; the
 * package's configuration kept once as .panel-orig, the panel's written,
 * the socket and service enabled and restarted; again, the same, with
 * the original not overwritten by the panel's. And over the wire. */
func TestDoHIsSetUp(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "systemctl.log")
	sc := filepath.Join(root, "systemctl")
	os.WriteFile(sc, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755)
	toml := filepath.Join(root, "etc", "dnscrypt-proxy", "dnscrypt-proxy.toml")
	l := NewLocal(Config{DoH: DoHConfig{Toml: toml, Systemctl: sc}})
	ctx := context.Background()
	if _, err := l.DoH(ctx); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("without the package: %v", err)
	}
	os.MkdirAll(filepath.Dir(toml), 0o755)
	os.WriteFile(toml, []byte("listen_addresses = []\nserver_names = ['cloudflare']\n"), 0o644)
	if _, err := l.DoH(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(toml)
	if string(b) != dohproxy.Render() {
		t.Errorf("written:\n%s", b)
	}
	if o, _ := os.ReadFile(toml + ".panel-orig"); !strings.Contains(string(o), "'cloudflare'") {
		t.Errorf("the package's not kept: %s", o)
	}
	if got, _ := os.ReadFile(log); string(got) != "enable dnscrypt-proxy.socket dnscrypt-proxy.service\nrestart dnscrypt-proxy.socket dnscrypt-proxy.service\n" {
		t.Errorf("systemctl: %s", got)
	}
	if _, err := l.DoH(ctx); err != nil {
		t.Fatal(err)
	}
	if o, _ := os.ReadFile(toml + ".panel-orig"); !strings.Contains(string(o), "'cloudflare'") {
		t.Errorf("the original was overwritten by the panel's: %s", o)
	}
	ops := &fakeOps{}
	cl := serveFake(t, ops, func(int32, uint32) error { return nil })
	if out, err := cl.DoH(ctx); err != nil || out != "set up" || !strings.Contains(strings.Join(ops.calls, ","), "doh") {
		t.Errorf("over the wire: %q %v %v", out, err, ops.calls)
	}
}
