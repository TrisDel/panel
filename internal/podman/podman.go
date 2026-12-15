/* Package podman talks to Podman's own API, over its unix socket (1.107.0;
 * design/appliances.md, the Containers module).
 *
 * # WHY THE API, NOT THE COMMAND
 *
 * The broker is confined, and `podman` run from it would be too: it writes
 * its locks under /run and its storage under /var/lib/containers, and
 * whatever container it started would stay confined for as long as it ran.
 * Podman's API service is started by systemd (podman.socket), outside the
 * broker's sandbox; the broker only connects to its socket, which Landlock
 * does not govern. So the work is Podman's, done where it belongs.
 *
 * Plainly: that socket is root. Whoever can use it can start a container
 * with the host's root filesystem in it. The broker could already have
 * systemd run anything (see README, "What the sandbox does"); this adds a
 * second door of the same kind, not a new kind.
 *
 * # WHAT IS HERE
 *
 * Only what the panel uses, against the libpod API's v4 paths -- which
 * Podman 4.3 (Debian 12) and 5.x (Debian 13) both serve. No third-party
 * client: the panel has no dependencies beyond SQLite.
 */
package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"panel/internal/modstate"
)

// DefaultSocket is where Debian's podman.socket listens.
const DefaultSocket = "/run/podman/podman.sock"

/* LabelModule marks a container the panel made, with the module it belongs
 * to. Only those are the panel's to start, stop and restart; anything else
 * running on the machine is shown and left alone. */
const LabelModule = "io.panel.module"

// ErrUnreachable is Podman's API not answering.
var ErrUnreachable = errors.New("Podman's service is not answering")

// Client talks to one Podman API socket.
type Client struct {
	Socket string
	http   *http.Client
}

// New makes a client for the socket at path.
func New(path string) *Client {
	if path == "" {
		path = DefaultSocket
	}
	return &Client{Socket: path, http: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
			MaxIdleConns:    2,
			IdleConnTimeout: 30 * time.Second,
		},
		Timeout: 60 * time.Second,
	}}
}

const base = "http://podman/v4.0.0/libpod"

// apiError is the body Podman answers a failure with.
type apiError struct {
	Cause    string `json:"cause"`
	Message  string `json:"message"`
	Response int    `json:"response"`
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		/* Unreachable only when the socket could not be connected to
		 * (review, 1.107.0): every client error is a net.Error, and a
		 * request that timed out on a busy Podman is not "not there". */
		var oe *net.OpError
		if errors.As(err, &oe) && oe.Op == "dial" {
			return ErrUnreachable
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("podman: it did not answer in time")
		}
		return fmt.Errorf("podman: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		/* 304 is Podman's "already so": starting a running container,
		 * stopping a stopped one. Not an error to anybody asking. */
		if resp.StatusCode == http.StatusNotModified {
			return nil
		}
		var e apiError
		if json.Unmarshal(b, &e) == nil && e.Message != "" {
			return fmt.Errorf("podman: %s", e.Message)
		}
		return fmt.Errorf("podman: %s", strings.TrimSpace(resp.Status))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Version is Podman's own.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"Version"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		return "", err
	}
	return v.Version, nil
}

// Port is a published port.
type Port struct {
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// Container is one container, as the Containers page shows it.
type Container struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Image    string            `json:"image"`
	State    string            `json:"state"` // running, exited, created, paused, ...
	Started  time.Time         `json:"started,omitzero"`
	ExitCode int               `json:"exit_code"`
	Restarts int               `json:"restarts"`
	Ports    []Port            `json:"ports,omitempty"`
	Networks []string          `json:"networks,omitempty"`
	Module   string            `json:"module,omitempty"` // the panel module it belongs to; "" if not the panel's
	Labels   map[string]string `json:"-"`
	/* Memory now, for a running one (Stats). Not the processor: with
	 * stream=false Podman's figure is the average since the container
	 * started (review, 1.107.0), which reads as "now" and is not. */
	MemBytes int64 `json:"mem_bytes,omitempty"`
	MemLimit int64 `json:"mem_limit,omitempty"`
}

// listed is libpod's /containers/json entry, the part used.
type listed struct {
	ID        string            `json:"Id"`
	Names     []string          `json:"Names"`
	Image     string            `json:"Image"`
	State     string            `json:"State"`
	StartedAt int64             `json:"StartedAt"`
	ExitCode  int               `json:"ExitCode"`
	Restarts  int               `json:"Restarts"`
	Ports     []Port            `json:"Ports"`
	Networks  []string          `json:"Networks"`
	Labels    map[string]string `json:"Labels"`
	IsInfra   bool              `json:"IsInfra"`
}

// List is every container on the machine, the panel's first, by name.
func (c *Client) List(ctx context.Context) ([]Container, error) {
	var got []listed
	if err := c.do(ctx, http.MethodGet, "/containers/json?all=true", nil, &got); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(got))
	for _, l := range got {
		if l.IsInfra {
			continue // a pod's own placeholder, nothing anybody runs
		}
		ct := Container{ID: l.ID, Image: l.Image, State: l.State, ExitCode: l.ExitCode,
			Restarts: l.Restarts, Ports: l.Ports, Networks: l.Networks, Labels: l.Labels,
			Module: l.Labels[LabelModule]}
		/* A container started under a module since renamed -- Jellyfin,
		 * labelled media until its unit is next written -- is the new
		 * module's (1.109.0). */
		if to, ok := modstate.Renamed[ct.Module]; ok {
			ct.Module = to
		}
		if len(l.Names) > 0 {
			ct.Name = l.Names[0]
		}
		if l.StartedAt > 0 {
			ct.Started = time.Unix(l.StartedAt, 0).UTC()
		}
		out = append(out, ct)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Module != "") != (out[j].Module != "") {
			return out[i].Module != ""
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Stats fills in memory and CPU for the running containers in list.
func (c *Client) Stats(ctx context.Context, list []Container) error {
	var names []string
	for _, ct := range list {
		if ct.State == "running" {
			names = append(names, ct.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	q := url.Values{"stream": {"false"}}
	for _, n := range names {
		q.Add("containers", n)
	}
	var got struct {
		Stats []struct {
			Name     string `json:"Name"`
			MemUsage int64  `json:"MemUsage"`
			MemLimit int64  `json:"MemLimit"`
		} `json:"Stats"`
	}
	if err := c.do(ctx, http.MethodGet, "/containers/stats?"+q.Encode(), nil, &got); err != nil {
		return err
	}
	by := map[string]int{}
	for i, ct := range list {
		by[ct.Name] = i
	}
	for _, s := range got.Stats {
		if i, ok := by[s.Name]; ok {
			list[i].MemBytes, list[i].MemLimit = s.MemUsage, s.MemLimit
		}
	}
	return nil
}

// Actions are what the panel may ask of a container of its own.
var Actions = []string{"start", "stop", "restart"}

/* Act starts, stops or restarts a container, by its id or name. The panel's
 * own are acted on through their systemd units (containers_verbs.go); this
 * is for tests and tools. */
func (c *Client) Act(ctx context.Context, name, action string) error {
	ok := false
	for _, a := range Actions {
		ok = ok || a == action
	}
	if !ok {
		return fmt.Errorf("%q is not something a container is asked to do", action)
	}
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/"+action, nil, nil)
}
