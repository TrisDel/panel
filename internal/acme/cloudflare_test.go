package acme

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* The challenge's record through Cloudflare's API (1.150.0, decision 236):
 * the zone found by walking up the name, the record made with the token,
 * waited for, and taken away after. */
func TestCloudflareKeepsTheChallengesRecord(t *testing.T) {
	var made, deleted []string
	var listed string // the TXT records there already, as JSON
	listed = "[]"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(403)
			w.Write([]byte(`{"success":false,"errors":[{"message":"Invalid API Token"}]}`))
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/zones":
			if r.URL.Query().Get("name") == "example.com" {
				w.Write([]byte(`{"success":true,"result":[{"id":"z1","name":"example.com"}]}`))
				return
			}
			w.Write([]byte(`{"success":true,"result":[]}`))
		case r.Method == "GET" && r.URL.Path == "/zones/z1/dns_records":
			if r.URL.Query().Get("type") != "TXT" || r.URL.Query().Get("name") != "_acme-challenge.home.example.com" {
				w.Write([]byte(`{"success":true,"result":[]}`))
				return
			}
			w.Write([]byte(`{"success":true,"result":` + listed + `}`))
		case r.Method == "POST" && r.URL.Path == "/zones/z1/dns_records":
			var rec map[string]any
			json.NewDecoder(r.Body).Decode(&rec)
			made = append(made, rec["type"].(string)+" "+rec["name"].(string)+" "+rec["content"].(string))
			w.Write([]byte(`{"success":true,"result":{"id":"r9"}}`))
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/zones/z1/dns_records/"):
			deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/zones/z1/dns_records/"))
			w.Write([]byte(`{"success":true,"result":{}}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"errors":[{"message":"no route"}]}`))
		}
	}))
	defer srv.Close()
	waited := ""
	cf := &Cloudflare{Token: "tok", API: srv.URL, Visible: func(_ context.Context, fqdn, value string) error {
		waited = fqdn + " " + value
		return nil
	}}
	ctx := context.Background()
	if id, zone, err := cf.Zone(ctx, "home.example.com"); err != nil || id != "z1" || zone != "example.com" {
		t.Fatalf("zone %q %q %v", id, zone, err)
	}
	if err := cf.Present(ctx, "_acme-challenge.home.example.com", "v4lue"); err != nil {
		t.Fatal(err)
	}
	if len(made) != 1 || made[0] != "TXT _acme-challenge.home.example.com v4lue" || waited != "_acme-challenge.home.example.com v4lue" {
		t.Errorf("made %v, waited for %q", made, waited)
	}
	if err := cf.CleanUp(ctx, "_acme-challenge.home.example.com", "v4lue"); err != nil || len(deleted) != 1 || deleted[0] != "r9" {
		t.Errorf("taken away: %v %v", deleted, err)
	}

	/* Already there with this value -- left by a try that stopped, the
	 * relay's first VPS (1.151.2): used, not made again (Cloudflare
	 * refuses an identical record), and taken away after. Another
	 * value beside it is not this one's. */
	made, deleted = nil, nil
	listed = `[{"id":"old","content":"something else"},{"id":"r7","content":"\"v4lue\""}]`
	if err := cf.Present(ctx, "_acme-challenge.home.example.com", "v4lue"); err != nil {
		t.Fatal(err)
	}
	if len(made) != 0 {
		t.Errorf("made again: %v", made)
	}
	cf.CleanUp(ctx, "_acme-challenge.home.example.com", "v4lue")
	if len(deleted) != 1 || deleted[0] != "r7" {
		t.Errorf("the one used was not taken away: %v", deleted)
	}

	// Never seen in time: taken away before saying so.
	made, deleted, listed = nil, nil, "[]"
	cf.Visible = func(context.Context, string, string) error { return errors.New("not seen in three minutes") }
	if err := cf.Present(ctx, "_acme-challenge.home.example.com", "v4lue"); err == nil {
		t.Error("not seen, and no error")
	}
	if len(made) != 1 || len(deleted) != 1 || deleted[0] != "r9" {
		t.Errorf("left behind when not seen: made %v, deleted %v", made, deleted)
	}
	if _, _, err := cf.Zone(ctx, "home.other.org"); err == nil || !strings.Contains(err.Error(), "no zone") {
		t.Errorf("a name in no zone: %v", err)
	}
	bad := &Cloudflare{Token: "wrong", API: srv.URL}
	if _, _, err := bad.Zone(ctx, "home.example.com"); err == nil || !strings.Contains(err.Error(), "Invalid API Token") {
		t.Errorf("a wrong token: %v", err)
	}
}
