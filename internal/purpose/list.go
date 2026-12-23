package purpose

/* The open domain list (1.230.0): v2fly/domain-list-community, MIT,
 * filtered by scripts/domains.mjs into domains.txt and carried in the
 * binary, so it goes out with each release and is signed with it. It
 * comes after panel's own table: what byName says wins. The operator's
 * own network was the measure -- of 395 sites in a week, panel named 47
 * and the list another 165. */

import (
	_ "embed"
	"strings"
	"sync"
)

//go:embed domains.txt
var domainsTxt string

type listed struct {
	group, name string // the list's group ("background", "reading", ...) and service, "" for none
}

var (
	listOnce   sync.Once
	listSuffix map[string]listed // a name and everything under it
	listExact  map[string]listed // only that name
	listFrom   string            // the header's first line: where the copy is from
)

func loadList() {
	listSuffix, listExact = map[string]listed{}, map[string]listed{}
	for _, line := range strings.Split(domainsTxt, "\n") {
		if strings.HasPrefix(line, "#") {
			if listFrom == "" {
				listFrom = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			}
			continue
		}
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			continue
		}
		l := listed{f[0], f[1]}
		for _, n := range strings.Fields(f[2]) {
			if strings.HasPrefix(n, "=") {
				listExact[n[1:]] = l
			} else {
				listSuffix[n] = l
			}
		}
	}
}

// ListFrom says which copy of the open domain list this panel carries.
func ListFrom() string {
	listOnce.Do(loadList)
	return listFrom
}

// lookupList is the open list's entry for name: exactly, else its longest suffix.
func lookupList(name string) (listed, bool) {
	listOnce.Do(loadList)
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if l, ok := listExact[name]; ok {
		return l, true
	}
	labels := strings.Split(name, ".")
	for i := 0; i < len(labels)-1; i++ {
		if l, ok := listSuffix[strings.Join(labels[i:], ".")]; ok {
			return l, true
		}
	}
	return listed{}, false
}

// fromList is the guess for a name the open list knows.
func fromList(name string) (Guess, bool) {
	l, ok := lookupList(name)
	if !ok {
		return Guess{}, false
	}
	who := l.name
	if who == "" {
		who = Site(name)
	}
	g := Guess{Service: who, Known: true, Basis: "The device looked up " + name + ", which is " + who + "'s, in the open domain list."}
	switch l.group {
	case "ads":
		g.Group, g.Doing = Ads, "Ads or tracking ("+who+")"
		if l.name == "" {
			g.Basis = "The device looked up " + name + ", which the open domain list counts as ads or tracking."
		}
	case "reports":
		g.Group, g.Doing = Reports, "Reporting to "+who
	case "background":
		g.Group, g.Doing = Background, who+" services"
		if strings.HasSuffix(who, "services") || strings.HasSuffix(who, "messages") {
			g.Doing = who
		}
		/* A browser asks for www.: somebody is on the site itself, not
		 * the phone on its maker's service. */
		if strings.HasPrefix(strings.ToLower(name), "www.") {
			g.Group, g.Doing = Browsing, "Browsing "+who
		}
	case "reading":
		g.Group, g.Doing = Browsing, "Reading "+who
	case "games":
		g.Group, g.Doing = Games, who
	case "calls":
		g.Group, g.Doing = Calls, who
	case "social":
		g.Group, g.Doing = Social, who
	case "shopping":
		g.Group, g.Doing = Shopping, who
	case "vpn":
		g.Group, g.Doing = VPN, "VPN ("+who+")"
	case "system":
		g.Group, g.Doing = System, who
	default:
		g.Group, g.Doing = Browsing, "Browsing "+who
	}
	if n, ok := groupNotes[g.Group]; ok {
		g.About, g.Block = n.about, n.block
	}
	return g, true
}
