package installer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"panel/internal/dohproxy"
	"panel/internal/durable"
)

/* Encrypted DNS (1.127.0; decisions 156-158): dnscrypt-proxy, Debian's
 * package, set up as the panel's. Here because it writes /etc and starts
 * units, which the confined broker does not do. */

// DoHConfig is where dnscrypt-proxy is. Paths are replaced in tests.
type DoHConfig struct {
	Toml      string // /etc/dnscrypt-proxy/dnscrypt-proxy.toml
	Systemctl string
}

func (c *DoHConfig) defaults() {
	if c.Toml == "" {
		c.Toml = "/etc/dnscrypt-proxy/dnscrypt-proxy.toml"
	}
	if c.Systemctl == "" {
		c.Systemctl = "systemctl"
	}
}

/* DoH writes dnscrypt-proxy's configuration (dohproxy.Render) over the
 * package's -- kept once beside it as .panel-orig, so it can be put back
 * by hand -- and starts its socket and service, enabled for every boot.
 * Refused when the package is not there: its directory is the sign. */
func (l *Local) DoH(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cfg := l.cfg.DoH
	if _, err := os.Stat(filepath.Dir(cfg.Toml)); err != nil {
		return "", errors.New("dnscrypt-proxy is not installed")
	}
	var said []string
	if b, err := os.ReadFile(cfg.Toml); err == nil && !strings.HasPrefix(string(b), dohproxy.Marker) {
		orig := cfg.Toml + ".panel-orig"
		if _, err := os.Stat(orig); errors.Is(err, fs.ErrNotExist) {
			if err := durable.WriteFile(orig, b, 0o644); err != nil {
				return "", err
			}
			said = append(said, "kept the package's configuration as "+orig)
		}
	}
	if err := durable.WriteFile(cfg.Toml, []byte(dohproxy.Render()), 0o644); err != nil {
		return "", err
	}
	said = append(said, "wrote "+cfg.Toml)
	for _, args := range [][]string{
		{"enable", "dnscrypt-proxy.socket", "dnscrypt-proxy.service"},
		{"restart", "dnscrypt-proxy.socket", "dnscrypt-proxy.service"},
	} {
		if out, err := l.run(ctx, cfg.Systemctl, args...); err != nil {
			return strings.Join(said, "; "), fmt.Errorf("systemctl %s: %s", args[0], firstLine(out, err))
		}
	}
	said = append(said, "started dnscrypt-proxy, answering on "+dohproxy.Listen)
	return strings.Join(said, "; "), nil
}
