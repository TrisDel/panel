package api

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"panel/internal/owners"
	"panel/internal/purpose"
	"panel/internal/store"
)

/* 1.156.0: the module's flows, with what only the core knows -- the
 * owner, the device's name here and whose it is, a name given, and the
 * guess. */
func TestConnectionsAreJoinedWithWhatTheCoreKnows(t *testing.T) {
	var reply flowsReply
	add := func(dir, device, mac, devName, kind, far, name string, port, local uint16) {
		reply.Flows = append(reply.Flows, struct {
			ID         uint32   `json:"id"`
			Dir        string   `json:"dir"`
			Proto      string   `json:"proto"`
			Device     string   `json:"device"`
			MAC        string   `json:"mac"`
			DeviceName string   `json:"device_name"`
			Kind       string   `json:"kind"`
			LocalPort  uint16   `json:"local_port"`
			Far        string   `json:"far"`
			FarPort    uint16   `json:"far_port"`
			Name       string   `json:"name"`
			Down       uint64   `json:"down"`
			Up         uint64   `json:"up"`
			Counted    bool     `json:"counted"`
			RateDown   *float64 `json:"rate_down"`
			RateUp     *float64 `json:"rate_up"`
			Start      int64    `json:"start"`
		}{Dir: dir, Proto: "tcp", Device: device, MAC: mac, DeviceName: devName, Kind: kind, Far: far, Name: name, FarPort: port, LocalPort: local})
	}
	add("out", "192.168.50.72", "AA:AA:AA:AA:AA:01", "Samsung-TV", "Smart TV", "45.57.1.1", "ipv4-c001.1.oca.nflxvideo.net", 443, 50000)
	add("out", "192.168.50.23", "aa:aa:aa:aa:aa:02", "", "Windows PC", "185.199.108.10", "", 51820, 51820)
	add("out", "192.168.50.23", "aa:aa:aa:aa:aa:02", "", "Windows PC", "142.250.74.110", "", 443, 50001)
	add("self", "", "", "", "", "203.0.113.9", "", 443, 50002)
	add("in", "192.168.50.40", "aa:aa:aa:aa:aa:03", "", "", "203.0.113.9", "", 50003, 22)
	add("out", "192.168.50.99", "", "", "", "93.184.216.34", "Example.com", 443, 50004)
	reply.Flows[1].Proto = "udp"

	owner := func(a netip.Addr) (owners.Owner, bool) {
		switch a.String() {
		case "185.199.108.10":
			return owners.Owner{ASN: 60068, Name: "CDN77 - Datacamp Limited", Country: "NL"}, true
		case "142.250.74.110":
			return owners.Owner{ASN: 15169, Name: "GOOGLE - Google LLC", Country: "US"}, true
		}
		return owners.Owner{}, false
	}
	seen := map[string]store.DeviceSeen{"aa:aa:aa:aa:aa:02": {MAC: "aa:aa:aa:aa:aa:02", Name: "aidenpc"}}
	whose := map[string]string{"aa:aa:aa:aa:aa:02": "Robin"}
	got := connections(reply, owner, seen, whose, map[string]store.FarName{"name:example.com": {Name: "Our site", SetBy: "anna"}})
	if len(got) != 6 {
		t.Fatalf("%d", len(got))
	}
	say := func(c connView) string {
		return strings.Join([]string{c.DeviceName, c.Person, c.Group, c.Doing, c.Owner, c.Country, c.Key, c.Given}, "|")
	}
	want := []string{
		"Samsung-TV||video|Watching Netflix|||name:ipv4-c001.1.oca.nflxvideo.net|",
		"aidenpc|Robin|unknown|Not recognised|Datacamp|NL|addr:185.199.108.10|",
		"aidenpc|Robin|browsing|Google|Google|US|addr:142.250.74.110|",
		"This panel||unknown|Not recognised|||addr:203.0.113.9|",
		"192.168.50.40||outside|From outside: SSH, a remote login|||addr:203.0.113.9|",
		"192.168.50.99||browsing|Our site|||name:example.com|Our site",
	}
	for i, w := range want {
		if say(got[i]) != w {
			t.Errorf("%d:\n got %s\nwant %s", i, say(got[i]), w)
		}
	}
	if got[1].Known || !got[0].Known || !got[5].Known || got[5].Basis != "Called Our site here, by anna." {
		t.Errorf("known: %v %v %v %q", got[1].Known, got[0].Known, got[5].Known, got[5].Basis)
	}
	if got[1].Service != "a VPN (WireGuard's port)" {
		t.Errorf("the guess: %+v", got[1].Guess)
	}
	// A name given to what was not recognised: known now, and browsing.
	named := connections(reply, owner, seen, whose, map[string]store.FarName{"addr:185.199.108.10": {Name: "Work VPN"}})
	if !named[1].Known || named[1].Group != purpose.Browsing || named[1].Doing != "Work VPN" || named[1].Basis != "Called Work VPN here." {
		t.Errorf("named: %+v", named[1])
	}
	/* A whole site, as a game (1.230.0): "Playing Rustoria", under Games,
	 * for every name under it; a name for the one name wins. */
	reply.Flows[5].Name = "eu1.rustoria.uk"
	site := map[string]store.FarName{"site:rustoria.uk": {Name: "Rustoria", Kind: "games", SetBy: "robin"}}
	if c := connections(reply, owner, seen, whose, site)[5]; c.Group != purpose.Games || c.Doing != "Playing Rustoria" ||
		c.GivenKey != "site:rustoria.uk" || c.Site != "rustoria.uk" || c.Key != "name:eu1.rustoria.uk" ||
		c.Basis != "Called Rustoria here, a game, by robin. For all of rustoria.uk." {
		t.Errorf("the whole site: %+v", c)
	}
	site["name:eu1.rustoria.uk"] = store.FarName{Name: "The EU server"}
	if c := connections(reply, owner, seen, whose, site)[5]; c.Doing != "The EU server" || c.GivenKey != "name:eu1.rustoria.uk" {
		t.Errorf("the one name: %+v", c)
	}
	// Without an owner list, the same, by name and port.
	plain := connections(reply, nil, nil, nil, nil)
	if plain[2].Group != purpose.Unknown || plain[0].Group != purpose.Video {
		t.Errorf("without owners: %+v / %+v", plain[2].Guess, plain[0].Guess)
	}
}

// The endpoints: who may read, who may name, and a name kept and taken away.
func TestConnectionsAndNamingAreGuarded(t *testing.T) {
	api, st, _, _ := householdPanel(t)
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	anna := &panelClient{t: t, h: api.Handler()}
	anna.signIn("anna", "household pass 1")
	// Everyone's, read only, since 1.171.0 (decision 305).
	if code, _ := anna.do("GET", "/api/connections", ""); code != 200 {
		t.Errorf("the household role cannot read the connections: %d", code)
	}
	if code, _ := anna.do("POST", "/api/connections/name", `{"key":"addr:1.2.3.4","name":"x"}`); code != 403 {
		t.Errorf("the household role names: %d", code)
	}
	// No network module here: said, not an error.
	if code, got := admin.do("GET", "/api/connections", ""); code != 200 || got["unavailable"] == nil {
		t.Errorf("no module: %d %v", code, got)
	}
	if code, got := admin.do("POST", "/api/connections/name", `{"key":"addr:185.199.108.10","name":"Work VPN"}`); code != 200 || got["ok"] != true {
		t.Fatalf("naming: %d %v", code, got)
	}
	names, _ := st.FarNames(context.Background())
	if names["addr:185.199.108.10"].Name != "Work VPN" || names["addr:185.199.108.10"].SetBy != "admin1" {
		t.Errorf("kept: %+v", names)
	}
	if code, _ := admin.do("POST", "/api/connections/name", `{"key":"185.199.108.10","name":"x"}`); code != 400 {
		t.Errorf("a bad key: %d", code)
	}
	admin.do("POST", "/api/connections/name", `{"key":"addr:185.199.108.10","name":""}`)
	if names, _ := st.FarNames(context.Background()); len(names) != 0 {
		t.Errorf("not taken away: %+v", names)
	}
	/* For the whole site, as a game (1.230.0): the name for the one name it
	 * had goes, the site's covers it. */
	admin.do("POST", "/api/connections/name", `{"key":"name:eu1.rustoria.uk","name":"EU"}`)
	if code, got := admin.do("POST", "/api/connections/name", `{"key":"name:eu1.rustoria.uk","name":"Rustoria","kind":"games","site":true,"was":"name:eu1.rustoria.uk"}`); code != 200 {
		t.Fatalf("for the site: %d %v", code, got)
	}
	if names, _ := st.FarNames(context.Background()); len(names) != 1 || names["site:rustoria.uk"].Kind != "games" {
		t.Errorf("the site: %+v", names)
	}
	if code, _ := admin.do("POST", "/api/connections/name", `{"key":"name:eu1.rustoria.uk","name":"x","kind":"weather"}`); code != 400 {
		t.Errorf("a kind there isn't: %d", code)
	}
	admin.do("POST", "/api/connections/name", `{"key":"site:rustoria.uk","name":""}`)
	es, _ := st.ListAudit(context.Background(), store.AuditQuery{Action: "core.connections.name", Limit: 5})
	if len(es) != 3 || es[0].Detail != "Rustoria (a game)" || es[0].Target != "site:rustoria.uk" {
		t.Errorf("the trail: %+v", es)
	}
	es = es[2:]
	if len(es) != 1 || es[0].Target != "addr:185.199.108.10" || es[0].Actor != "admin1" {
		t.Errorf("the trail: %+v", es)
	}
}
