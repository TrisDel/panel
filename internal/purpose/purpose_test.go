package purpose

import (
	"strings"
	"testing"
)

func TestAConnectionIsGuessedFromItsNameOwnerAndPort(t *testing.T) {
	cases := []struct {
		in                    In
		group, doing, service string
		known                 bool
	}{
		// By the name asked, its longest known ending.
		{In{Name: "ipv4-c001-ams001-ix.1.oca.nflxvideo.net", Proto: "tcp", Port: 443, Dir: "out"}, Video, "Watching Netflix", "Netflix", true},
		{In{Name: "rr3---sn-5hne6nzk.googlevideo.com", Proto: "udp", Port: 443, Dir: "out"}, Video, "Watching YouTube", "YouTube", true},
		{In{Name: "teams.microsoft.com", Proto: "tcp", Port: 443, Dir: "out"}, Calls, "Teams", "Teams", true},
		{In{Name: "ctldl.windowsupdate.com", Proto: "tcp", Port: 80, Dir: "out"}, Backup, "Updating Windows", "Windows Update", true},
		{In{Name: "gs-loc.apple.com", Proto: "tcp", Port: 443, Dir: "self"}, Background, "Apple services", "Apple", true}, // the open list (1.230.0)
		// A name unknown: browsing its site; a known owner gives the purpose.
		{In{Name: "api.github.com", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Browsing GitHub", "GitHub", true},
		{In{Name: "www.bbc.co.uk", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Reading BBC", "BBC", true},
		{In{Name: "edge-042.example-cdn.net", Owner: "NETFLIX-ASN", Proto: "tcp", Port: 443, Dir: "out"}, Video, "Watching Netflix", "Netflix", true},
		{In{Name: "something.example", Proto: "udp", Port: 3478, Dir: "out"}, Calls, "A call (STUN and TURN, which calls use), something.example", "something.example", true},
		{In{Name: "lh3.googleusercontent.com", Owner: "GOOGLE - Google LLC", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Browsing Google", "Google", true},
		{In{Name: "x.example", Proto: "udp", Port: 3480, Dir: "out"}, Calls, "A call (STUN and TURN, which calls use), x.example", "x.example", true},
		// No name: the owner, if known -- anywhere in its description.
		{In{Owner: "PLAYSTATION - Sony Interactive Entertainment LLC", Proto: "tcp", Port: 443, Dir: "out"}, Games, "PlayStation", "PlayStation Network", true},
		{In{Owner: "GOOGLE - Google LLC", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Google", "Google", true},
		{In{Owner: "VALVE-CORPORATION", Proto: "udp", Port: 27015, Dir: "out"}, Games, "Steam", "Steam", true},
		// Neither: not recognised, with what the port suggests.
		{In{Owner: "CDN77 - Datacamp Limited", Proto: "udp", Port: 51820, Dir: "out"}, Unknown, "Not recognised", "a VPN (WireGuard's port)", false},
		{In{Proto: "tcp", Port: 31337, Dir: "out"}, Unknown, "Not recognised", "", false},
		/* The panel's own DNS asking its resolver (1.168.0): the house's
		 * workings; a device asking one past the panel is not recognised,
		 * with why; a name looked up says what it is, as ever. */
		{In{Owner: "ZIGGO", Proto: "udp", Port: 53, Dir: "self"}, System, "Asking names for the house", "DNS", true},
		{In{Proto: "tcp", Port: 53, Dir: "self"}, System, "Asking names for the house", "DNS", true},
		{In{Proto: "tcp", Port: 853, Dir: "self"}, System, "Asking names for the house", "DNS", true},
		{In{Proto: "udp", Port: 853, Dir: "self"}, Unknown, "Not recognised", "", false},
		{In{Proto: "udp", Port: 54, Dir: "self"}, Unknown, "Not recognised", "", false},
		{In{Proto: "udp", Port: 53, Dir: "out"}, Unknown, "Not recognised", "DNS, past the panel's own", false},
		{In{Name: "dns.google", Proto: "tcp", Port: 853, Dir: "self"}, System, "DNS over TLS, past the panel's own DNS, dns.google", "dns.google", true},
		/* E-mail (1.180.1, decision 358): the provider, by the name or the
		 * owner, on a mail port; reading or sending by which. */
		{In{Owner: "GOOGLE - Google LLC", Proto: "tcp", Port: 993, Dir: "out"}, Mail, "Reading e-mail (Gmail)", "Gmail", true},
		{In{Owner: "MICROSOFT-CORP-MSN-AS-BLOCK", Proto: "tcp", Port: 587, Dir: "out"}, Mail, "Sending e-mail (Outlook)", "Outlook", true},
		{In{Owner: "APPLE-ENGINEERING", Proto: "tcp", Port: 995, Dir: "out"}, Mail, "Reading e-mail (iCloud Mail)", "iCloud Mail", true},
		{In{Name: "imap.gmail.com", Proto: "tcp", Port: 993, Dir: "out"}, Mail, "Reading e-mail (Gmail)", "Gmail", true},
		{In{Name: "smtp.office365.com", Owner: "MICROSOFT", Proto: "tcp", Port: 465, Dir: "out"}, Mail, "Sending e-mail (Outlook)", "Outlook", true},
		{In{Name: "mail.example.nl", Proto: "tcp", Port: 143, Dir: "out"}, Mail, "Reading e-mail (example.nl)", "example.nl", true},
		{In{Name: "mx.example.nl", Owner: "GOOGLE", Proto: "tcp", Port: 25, Dir: "out"}, Mail, "Sending e-mail (Gmail)", "Gmail", true},
		// The same address on the web's port is Google, as before; on no name and no owner, not recognised.
		{In{Name: "imap.gmail.com", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Browsing Google", "Google", true},
		{In{Proto: "tcp", Port: 993, Dir: "out"}, Unknown, "Not recognised", "e-mail (IMAP)", false},
		{In{Owner: "CDN77", Proto: "tcp", Port: 110, Dir: "out"}, Unknown, "Not recognised", "e-mail (POP)", false},
		{In{Owner: "GOOGLE", Proto: "udp", Port: 993, Dir: "out"}, Browsing, "Google", "Google", true},
		// In from outside: by the house's port.
		{In{Proto: "tcp", Port: 50000, Local: 22, Dir: "in"}, Outside, "From outside: SSH, a remote login", "From outside", true},
		{In{Proto: "tcp", Port: 50000, Local: 32400, Dir: "in"}, Outside, "From outside, to port 32400", "From outside", true},
	}
	for _, c := range cases {
		g := Classify(c.in)
		if g.Group != c.group || g.Doing != c.doing || g.Service != c.service || g.Known != c.known || g.Basis == "" {
			t.Errorf("%+v:\n got %+v\nwant %s / %q / %q / %v", c.in, g, c.group, c.doing, c.service, c.known)
		}
	}
	if g := Classify(In{Owner: "GOOGLE - Google LLC", Proto: "tcp", Port: 993, Dir: "out"}); g.Basis != "The address is Google's; port 993 is e-mail (IMAP)." {
		t.Errorf("Gmail's basis: %q", g.Basis)
	}
	if g := Classify(In{Name: "mx.example.nl", Owner: "GOOGLE", Proto: "tcp", Port: 25, Dir: "out"}); g.Basis != "The device looked up mx.example.nl, on Google's network; port 25 is sending e-mail." {
		t.Errorf("a name on Google's network: %q", g.Basis)
	}
	if g := Classify(In{Name: "imap.gmail.com", Proto: "tcp", Port: 993, Dir: "out"}); g.Basis != "The device looked up imap.gmail.com; port 993 is e-mail (IMAP)." {
		t.Errorf("by name: %q", g.Basis)
	}
	g := Classify(In{Owner: "CDN77", Proto: "udp", Port: 51820, Dir: "out"})
	if g.Basis != "No device looked this address up by name, so it got it some other way. Port 51820 over UDP suggests a VPN (WireGuard's port)." {
		t.Errorf("the basis: %q", g.Basis)
	}
}

func TestEveryGroupHasAHeadingAndEveryServiceAGroup(t *testing.T) {
	titles := map[string]bool{}
	for _, g := range Groups {
		titles[g.ID] = g.Title != ""
	}
	for name, s := range byName {
		if !titles[s.group] || s.name == "" || s.doing == "" {
			t.Errorf("%s: %+v", name, s)
		}
	}
	for _, o := range byOwner {
		if !titles[o.svc.group] {
			t.Errorf("%s: %+v", o.match, o.svc)
		}
	}
	for _, p := range byPort {
		if !titles[p.group] || p.lo > p.hi {
			t.Errorf("port %+v", p)
		}
	}
}

func TestASiteIsItsRegistrablePart(t *testing.T) {
	for in, want := range map[string]string{"api.github.com": "github.com", "github.com": "github.com",
		"www.bbc.co.uk": "bbc.co.uk", "a.b.example.nl": "example.nl", "localhost": "localhost", "Mail.Google.COM.": "google.com"} {
		if got := Site(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

/* 1.209.0 (decisions 428-430): Plex by what each part does; reporting to
 * the maker, ads and smart home as groups of their own; a public DNS
 * service known by its address; and what blocking it does. */
func TestWhatAConnectionReallyIs(t *testing.T) {
	cases := []struct {
		in           In
		group, doing string
	}{
		{In{Name: "scrobbles.plex.tv", Proto: "tcp", Port: 443, Dir: "out"}, Reports, "Telling Plex what was played"},
		{In{Name: "abc123.def456.plex.direct", Proto: "tcp", Port: 32400, Dir: "out"}, Video, "Watching Plex (from a Plex server)"},
		{In{Name: "plex.tv", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Plex: account and finding servers"},
		{In{Name: "clients.plex.tv", Proto: "tcp", Port: 443, Dir: "out"}, Browsing, "Plex: account and finding servers"},
		{In{Name: "v10.events.data.microsoft.com", Proto: "tcp", Port: 443, Dir: "out"}, Reports, "Sending Windows diagnostic data"},
		{In{Name: "log-ingestion-eu.samsungacr.com", Proto: "tcp", Port: 443, Dir: "out"}, Reports, "Telling Samsung what's on the TV (ACR)"},
		{In{Name: "eu-acr4.alphonso.tv", Proto: "tcp", Port: 443, Dir: "out"}, Reports, "Telling LG's partner what's on the TV (ACR)"},
		{In{Name: "securepubads.g.doubleclick.net", Proto: "tcp", Port: 443, Dir: "out"}, Ads, "Ads (Google)"},
		{In{Name: "a1.tuyaeu.com", Proto: "tcp", Port: 8883, Dir: "out"}, Home, "A smart-home device (Tuya, Smart Life)"},
		{In{Addr: "9.9.9.9", Proto: "tcp", Port: 443, Dir: "out", Owner: "QUAD9-AS-1"}, Around, "Asking names past panel's DNS (Quad9)"},
		{In{Addr: "8.8.8.8", Proto: "udp", Port: 53, Dir: "out"}, Around, "Asking names past panel's DNS (Google DNS)"},
	}
	for _, c := range cases {
		g := Classify(c.in)
		if g.Group != c.group || g.Doing != c.doing || !g.Known {
			t.Errorf("%+v: %s, %q", c.in, g.Group, g.Doing)
		}
		if (g.Group == Reports || g.Group == Ads || g.Group == Home || g.Group == Around) && (g.About == "" || g.Block == "") {
			t.Errorf("%+v: no words for what it is or what blocking does", c.in)
		}
	}
	if g := Classify(In{Name: "scrobbles.plex.tv", Proto: "tcp", Port: 443, Dir: "out"}); !strings.Contains(g.Block, "watched") {
		t.Errorf("Plex's play reports, blocked: %q", g.Block)
	}
	// Pings (1.209.1): the panel's own line checks, and a device's.
	if g := Classify(In{Addr: "9.9.9.9", Proto: "icmp", Dir: "self"}); g.Group != System || g.Doing != "Checking the internet is up (ping)" {
		t.Errorf("the panel's own ping: %+v", g)
	}
	if g := Classify(In{Addr: "9.9.9.9", Proto: "icmp", Dir: "out"}); g.Group != System || !g.Known || !strings.Contains(g.Basis, "Quad9") {
		t.Errorf("a device's ping: %+v", g)
	}
	// A rented server is known by its owner; Apple's statistics are a report.
	if g := Classify(In{Addr: "148.251.40.113", Owner: "HETZNER-AS", Proto: "tcp", Port: 443, Dir: "out"}); g.Doing != "a server at Hetzner" || !g.Known {
		t.Errorf("Hetzner: %+v", g)
	}
	if g := Classify(In{Name: "metrics.icloud.com", Proto: "tcp", Port: 443, Dir: "out"}); g.Group != Reports {
		t.Errorf("metrics.icloud.com: %+v", g)
	}
	// The panel's own resolver asking Quad9 is still the house asking names.
	if g := Classify(In{Addr: "9.9.9.9", Proto: "tcp", Port: 853, Dir: "self"}); g.Group != System {
		t.Errorf("the panel's own DNS: %+v", g)
	}
	// Encrypted, over HTTPS (1.210.2): was "Not recognised".
	if g := Classify(In{Addr: "9.9.9.9", Proto: "tcp", Port: 443, Dir: "self"}); g.Group != System || g.Doing != "Asking names for the house, encrypted (Quad9)" {
		t.Errorf("the panel's own encrypted DNS: %+v", g)
	}
	// From a device it's still asking past panel.
	if g := Classify(In{Addr: "9.9.9.9", Proto: "tcp", Port: 443, Dir: "out"}); g.Group != Around {
		t.Errorf("a device's own DoH: %+v", g)
	}
	// A site neither panel nor the list knows is still its name.
	if g := Classify(In{Name: "eu1.example-rust-server.nl", Proto: "tcp", Port: 443, Dir: "out"}); g.Group != Browsing || g.Doing != "Browsing example-rust-server.nl" {
		t.Errorf("an unknown site: %+v", g)
	}
	// Every note is for a name the table has.
	for k := range notes {
		if _, ok := byName[k]; !ok {
			t.Errorf("a note for %s, which byName hasn't", k)
		}
	}
}

// The open domain list (1.230.0): after panel's own table, by name only.
func TestTheOpenListNamesWhatTheTableDoesnt(t *testing.T) {
	for _, c := range []struct {
		name, group, doing string
	}{
		{"connect-drcn.dbankcloud.com", Background, "Huawei services"},
		{"alt3-mtalk.google.com", Background, "Google push messages"},
		{"launches.appsflyersdk.com", Ads, "Ads or tracking (appsflyersdk.com)"},
		{"www.apple.com", Browsing, "Browsing Apple"}, // a browser on the site itself
		{"chatgpt.com", Browsing, "Browsing OpenAI"},
		// panel's own table first: the list has these too.
		{"www.netflix.com", Video, "Watching Netflix"},
		{"push.apple.com", Calls, "Apple notifications"},
		// The additions to the table.
		{"eu1.rustoria.uk", Games, "Playing Rust (Rustoria)"},
		{"api.psynet.gg", Games, "Playing Rocket League"},
		{"am.mullvad.net", VPN, "VPN (Mullvad)"},
		{"robin.edupage.org", Browsing, "School (EduPage)"},
		{"nas.home.arpa", System, "This home's own names"},
	} {
		g := Classify(In{Name: c.name, Proto: "tcp", Port: 443, Dir: "out"})
		if g.Group != c.group || g.Doing != c.doing || !g.Known {
			t.Errorf("%s: %+v, want %s %q", c.name, g, c.group, c.doing)
		}
	}
	// Exact names count only exactly; a whole top-level domain never.
	if l, ok := lookupList("x.alt3-mtalk.google.com"); ok && l.name == "Google push messages" {
		t.Errorf("an exact name counted under it: %+v", l)
	}
	if _, ok := lookupList("expo.dev"); ok {
		t.Error("expo.dev: a whole top-level domain from a registry list")
	}
	// Every group the list gives is one the page shows.
	listOnce.Do(loadList)
	shown := map[string]bool{"reading": true}
	for _, g := range Groups {
		shown[g.ID] = true
	}
	for _, m := range []map[string]listed{listSuffix, listExact} {
		for n, l := range m {
			if !shown[l.group] {
				t.Fatalf("%s: group %q", n, l.group)
			}
		}
	}
	if !strings.Contains(ListFrom(), "v2fly/domain-list-community") {
		t.Errorf("from: %q", ListFrom())
	}
}
