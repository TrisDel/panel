/* Package syncthing is the little of Syncthing's REST API the Apps module
 * uses (1.109.0; design/appliances.md, decision 74): whether it is up, and
 * setting its web page's name and password.
 *
 * Written against Syncthing 2.1.5's own code (lib/api: the X-API-Key
 * check, /rest/noauth/health, and PATCH /rest/config/gui, which hashes a
 * password that is not already a bcrypt hash before keeping it). The key
 * is Syncthing's own, from its config.xml, which it writes at its first
 * start; the panel reads it there and keeps nothing.
 *
 * Syncthing runs on this machine with host networking, so this talks to
 * 127.0.0.1.
 */
package syncthing

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Client talks to one Syncthing.
type Client struct {
	Base string // http://127.0.0.1:8384
	http *http.Client
}

/* New makes a client. It follows no redirect (review): the key goes in a
 * header, and a redirect would carry it wherever it pointed. */
func New(base string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// ErrNotAnswering is Syncthing not listening, or not up yet.
var ErrNotAnswering = errors.New("Syncthing is not answering")

// ErrRefused is Syncthing refusing the key.
var ErrRefused = errors.New("Syncthing refused its own key")

// ErrNoKey is a config.xml without a key: Syncthing has not started yet.
var ErrNoKey = errors.New("Syncthing has not written its settings yet; it may still be starting")

/* APIKey reads the key from Syncthing's config.xml. Only the <gui> part is
 * read; the file is Syncthing's and otherwise left alone. */
func APIKey(configXML string) (string, error) {
	b, err := os.ReadFile(configXML)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoKey
	}
	if err != nil {
		return "", err
	}
	var c struct {
		GUI struct {
			APIKey string `xml:"apikey"`
		} `xml:"gui"`
	}
	if err := xml.Unmarshal(b, &c); err != nil {
		return "", fmt.Errorf("Syncthing's settings could not be read: %w", err)
	}
	k := strings.TrimSpace(c.GUI.APIKey)
	if k == "" {
		return "", ErrNoKey
	}
	return k, nil
}

func (c *Client) do(ctx context.Context, method, path, key string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Refused, timed out, reset: all of them a Syncthing that is not up.
		return ErrNotAnswering
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrRefused
	case resp.StatusCode >= 300:
		return fmt.Errorf("Syncthing answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("Syncthing's answer could not be read: %w", err)
		}
	}
	return nil
}

// Health is whether Syncthing is up: /rest/noauth/health, no key.
func (c *Client) Health(ctx context.Context) error {
	var h struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/rest/noauth/health", "", nil, &h); err != nil {
		return err
	}
	if h.Status != "OK" {
		return ErrNotAnswering
	}
	return nil
}

// GUI is the web page's settings, as far as the panel reads them.
type GUI struct {
	User     string `json:"user"`
	Password string `json:"password"` // bcrypt, as Syncthing keeps it
	Address  string `json:"address"`  // where it listens: 127.0.0.1:8384 until it has a password
}

// ReadGUI reads the web page's name and (hashed) password.
func (c *Client) ReadGUI(ctx context.Context, key string) (GUI, error) {
	var g GUI
	err := c.do(ctx, http.MethodGet, "/rest/config/gui", key, nil, &g)
	return g, err
}

/* SetPassword sets the web page's name and password, and where it
 * listens, in one change -- so it is never open beyond this machine
 * without them -- and reads them back: the name as given, the password
 * kept as a bcrypt hash, the address as given, or it failed. Syncthing
 * restarts its web page for a new address, so the reading back waits for
 * it. The password is sent once, to 127.0.0.1, and not kept. */
func (c *Client) SetPassword(ctx context.Context, key, user, password, address string) error {
	body := map[string]string{"user": user, "password": password}
	if address != "" {
		body["address"] = address
	}
	if err := c.do(ctx, http.MethodPatch, "/rest/config/gui", key, body, nil); err != nil {
		return err
	}
	var g GUI
	var err error
	for i := 0; i < 20; i++ {
		if g, err = c.ReadGUI(ctx, key); !errors.Is(err, ErrNotAnswering) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	if g.User != user || !strings.HasPrefix(g.Password, "$2") || (address != "" && g.Address != address) {
		return errors.New("Syncthing did not keep the name and password")
	}
	return nil
}
