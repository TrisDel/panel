package acme

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

/* Cloudflare puts the DNS challenge's record in place (1.150.0, decision
 * 236): a TXT record at _acme-challenge.<name>, through Cloudflare's API
 * with a token that may edit the zone's DNS, taken away after. The zone is
 * found by walking up the name -- home.example.com, then example.com. */
type Cloudflare struct {
	Token string
	// API is https://api.cloudflare.com/client/v4 (a test's to replace).
	API  string
	HTTP *http.Client
	// Visible waits until resolvers on the internet answer the record; a
	// test's to replace. Nil uses Cloudflare's and Google's.
	Visible func(ctx context.Context, fqdn, value string) error

	ids map[string]string // "fqdn value" -> zone/record, for CleanUp
}

const cloudflareAPI = "https://api.cloudflare.com/client/v4"

type cfResponse struct {
	Success bool                       `json:"success"`
	Errors  []struct{ Message string } `json:"errors"`
	Result  json.RawMessage            `json:"result"`
}

func (c *Cloudflare) call(ctx context.Context, method, path string, body any, out any) error {
	api := c.API
	if api == "" {
		api = cloudflareAPI
	}
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, api+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r cfResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("Cloudflare answered %s", resp.Status)
	}
	if !r.Success {
		var msgs []string
		for _, e := range r.Errors {
			msgs = append(msgs, e.Message)
		}
		if len(msgs) == 0 {
			msgs = append(msgs, resp.Status)
		}
		return fmt.Errorf("Cloudflare: %s", strings.Join(msgs, "; "))
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// Zone is the zone a name is in, and the zone's name.
func (c *Cloudflare) Zone(ctx context.Context, name string) (id, zone string, err error) {
	labels := strings.Split(strings.TrimSuffix(name, "."), ".")
	for i := 0; i < len(labels)-1; i++ {
		cand := strings.Join(labels[i:], ".")
		var zones []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := c.call(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(cand), nil, &zones); err != nil {
			return "", "", err
		}
		if len(zones) > 0 {
			return zones[0].ID, zones[0].Name, nil
		}
	}
	return "", "", fmt.Errorf("the token sees no zone that %s is in", name)
}

func (c *Cloudflare) Present(ctx context.Context, fqdn, value string) error {
	zone, _, err := c.Zone(ctx, strings.TrimPrefix(fqdn, "_acme-challenge."))
	if err != nil {
		return err
	}
	/* One already saying this value is used, not made again (1.151.2):
	 * Let's Encrypt gives the same value to the next try, a try that
	 * stopped may have left it, and Cloudflare refuses an identical
	 * record -- which stopped the relay on its first VPS. */
	var have []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	q := "?type=TXT&name=" + url.QueryEscape(fqdn)
	if err := c.call(ctx, http.MethodGet, "/zones/"+zone+"/dns_records"+q, nil, &have); err != nil {
		return err
	}
	id := ""
	for _, h := range have {
		if strings.Trim(h.Content, `"`) == value {
			id = h.ID
		}
	}
	if id == "" {
		var rec struct {
			ID string `json:"id"`
		}
		if err := c.call(ctx, http.MethodPost, "/zones/"+zone+"/dns_records",
			map[string]any{"type": "TXT", "name": fqdn, "content": value, "ttl": 60}, &rec); err != nil {
			return err
		}
		id = rec.ID
	}
	if c.ids == nil {
		c.ids = map[string]string{}
	}
	c.ids[fqdn+" "+value] = zone + "/" + id
	visible := c.Visible
	if visible == nil {
		visible = resolversAnswer
	}
	if err := visible(ctx, fqdn, value); err != nil {
		/* Taken away when the try ends here: nothing else will, as the
		 * challenge's own clean-up is only for a record that was seen. */
		c.CleanUp(context.WithoutCancel(ctx), fqdn, value)
		return err
	}
	return nil
}

func (c *Cloudflare) CleanUp(ctx context.Context, fqdn, value string) error {
	zr, ok := c.ids[fqdn+" "+value]
	if !ok {
		return nil
	}
	delete(c.ids, fqdn+" "+value)
	zone, rec, _ := strings.Cut(zr, "/")
	return c.call(ctx, http.MethodDelete, "/zones/"+zone+"/dns_records/"+rec, nil, nil)
}

/* SetAddress makes name's record of type typ ("A" or "AAAA") say content,
 * not proxied -- Cloudflare's proxy would end the TLS itself (1.151.0,
 * decision 242). A record that is already there saying something else is
 * not replaced: it is somebody's, and the relay would take it away later. */
func (c *Cloudflare) SetAddress(ctx context.Context, name, typ, content string) error {
	zone, _, err := c.Zone(ctx, name)
	if err != nil {
		return err
	}
	var have []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
		Proxied bool   `json:"proxied"`
	}
	q := "?type=" + url.QueryEscape(typ) + "&name=" + url.QueryEscape(name)
	if err := c.call(ctx, http.MethodGet, "/zones/"+zone+"/dns_records"+q, nil, &have); err != nil {
		return err
	}
	for _, h := range have {
		/* One made by hand beforehand is used (1.152.0, the operator's
		 * relay) -- unless Cloudflare proxies it: then a browser and a
		 * panel meet Cloudflare, not the relay, and the TLS ends there. */
		if h.Content == content && h.Proxied {
			return fmt.Errorf("%s's %s record is proxied by Cloudflare (the orange cloud); set it to DNS only", name, typ)
		}
		if h.Content == content {
			return nil
		}
	}
	if len(have) > 0 {
		return fmt.Errorf("%s already has an %s record, %s; take it away at Cloudflare first", name, typ, have[0].Content)
	}
	return c.call(ctx, http.MethodPost, "/zones/"+zone+"/dns_records",
		map[string]any{"type": typ, "name": name, "content": content, "ttl": 300, "proxied": false,
			"comment": "panel-relay"}, nil)
}

// RemoveAddress takes away name's record of type typ that says content; one saying anything else is left.
func (c *Cloudflare) RemoveAddress(ctx context.Context, name, typ, content string) error {
	zone, _, err := c.Zone(ctx, name)
	if err != nil {
		return err
	}
	var have []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	q := "?type=" + url.QueryEscape(typ) + "&name=" + url.QueryEscape(name)
	if err := c.call(ctx, http.MethodGet, "/zones/"+zone+"/dns_records"+q, nil, &have); err != nil {
		return err
	}
	for _, h := range have {
		if h.Content == content {
			if err := c.call(ctx, http.MethodDelete, "/zones/"+zone+"/dns_records/"+h.ID, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

/* resolversAnswer waits until Cloudflare's and Google's resolvers both
 * answer the record, at most three minutes: Let's Encrypt asks from
 * several places, and a record one of them has not seen yet fails the
 * challenge for good. */
func resolversAnswer(ctx context.Context, fqdn, value string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ask := func(server string) bool {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, server)
		}}
		txts, err := r.LookupTXT(ctx, fqdn)
		if err != nil {
			return false
		}
		for _, t := range txts {
			if t == value {
				return true
			}
		}
		return false
	}
	for {
		if ask("1.1.1.1:53") && ask("8.8.8.8:53") {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("the record did not show in Cloudflare's and Google's resolvers in three minutes")
		case <-time.After(5 * time.Second):
		}
	}
}
