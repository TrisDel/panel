package dohproxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The encoder, against a stamp published in dnscrypt-proxy's own resolver list.
func TestStampIsTheSpecifications(t *testing.T) {
	cf := Server{Addr: "1.0.0.1", Host: "dns.cloudflare.com", Path: "/dns-query", Props: PropDNSSEC | PropNoLog | PropNoFilter}
	if got, want := Stamp(cf), "sdns://AgcAAAAAAAAABzEuMC4wLjEAEmRucy5jbG91ZGZsYXJlLmNvbQovZG5zLXF1ZXJ5"; got != want {
		t.Errorf("stamp\n got %s\nwant %s", got, want)
	}
}

/* The configuration: DoH only, the two servers, no cache, no query log,
 * Debian's socket; and the real dnscrypt-proxy takes it where it is here. */
func TestRenderedConfiguration(t *testing.T) {
	c := Render()
	for _, want := range []string{"listen_addresses = []", "server_names = ['panel-cloudflare', 'panel-quad9']",
		"doh_servers = true", "dnscrypt_servers = false", "cache = false", "[static.'panel-quad9']"} {
		if !strings.Contains(c, want) {
			t.Errorf("no %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "query_log") || strings.Contains(c, "[sources") {
		t.Errorf("a query log, or a list to download:\n%s", c)
	}
	if !strings.HasPrefix(c, Marker) {
		t.Error("not marked as the panel's")
	}
	bin, err := exec.LookPath("dnscrypt-proxy")
	if err != nil {
		t.Skip("no dnscrypt-proxy here")
	}
	f := filepath.Join(t.TempDir(), "dnscrypt-proxy.toml")
	os.WriteFile(f, []byte(c), 0o644)
	out, err := exec.Command(bin, "-config", f, "-check").CombinedOutput()
	if err != nil {
		t.Fatalf("dnscrypt-proxy refuses it: %v\n%s", err, out)
	}
	out, err = exec.Command(bin, "-config", f, "-list").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "panel-cloudflare") || !strings.Contains(string(out), "panel-quad9") {
		t.Errorf("its servers: %v\n%s", err, out)
	}
}
