package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

/* A module asked for something by this tier of its own accord, rather than
 * on a browser's behalf: Home's cards (home.go).
 *
 * The dashboard's figures were pushed from here as panel.vitals, every two
 * seconds while anybody had any page open, from 1.36 to 1.98. Home's cards
 * replaced it at 1.99.0: each card at its own pace, only while a Home is
 * open.
 *
 * The socket is dialled directly rather than through modreg's ReverseProxy:
 * a proxy is for forwarding a browser's request and response as-is. */

var errModuleUnavailable = errors.New("module unavailable")

/* moduleGetAs makes one internal GET against a module's socket, with the
 * one grant the request needs and no more -- a Home card is fetched with the
 * permission its manifest declares. A wildcard would hand every module a
 * caller that can do anything, on the strength of nobody else being able to
 * reach the socket, which is true and is not a reason to stop being
 * specific. */
func (s *Server) moduleGetAs(ctx context.Context, id, path, grant string, out any) error {
	mod, ok := s.cfg.Modules.Get(id)
	if !ok || !mod.Available || !mod.Enabled {
		return errModuleUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://module"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Panel-User", "home")
	req.Header.Set("X-Panel-User-Id", "0")
	req.Header.Set("X-Panel-Grants", grant)
	resp, err := moduleClient(mod.Socket).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errModuleUnavailable
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

/* moduleClients keeps one client per socket, so its connections are kept
 * open between requests: the traffic card is asked for twice a second. */
var moduleClients sync.Map // socket -> *http.Client

func moduleClient(sock string) *http.Client {
	if c, ok := moduleClients.Load(sock); ok {
		return c.(*http.Client)
	}
	c, _ := moduleClients.LoadOrStore(sock, &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	})
	return c.(*http.Client)
}
