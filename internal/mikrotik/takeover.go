package mikrotik

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

/* Taking a new AP over (1.218.0): what the operator typed into his wAP ax's
 * terminal by hand on 2 December 2026, done by the panel after Bootstrap.
 *
 * A MikroTik reset to CAP mode (hold the reset button while it starts until
 * the light stays on) bridges its ports, asks the panel for an address and
 * waits for a central controller (CAPsMAN) to switch its Wi-Fi on; the
 * panel can reach it, but its radios stay off ("no connection to
 * CAPsMAN"). Out of the box it is a router instead, whose firewall keeps
 * the panel out: that one is not taken over here (the Add drawer's block of
 * commands makes it reachable first).
 *
 * TakeOver, with the panel's own account:
 *   1. ends CAP mode ("/interface/wifi/cap enabled=no");
 *   2. gives each network back to the AP (configuration.manager=local), on
 *      the bridge CAP mode set up (its slaves-datapath, "capdp" ->
 *      bridgeLocal), or as a port of the AP's one bridge when none is set;
 *   3. sets each radio's network: the name, the password (WPA2 and WPA3),
 *      on, and 5 GHz at most 80 MHz wide (the operator's choice);
 *   4. the country, on its own, so a name the AP does not know costs only
 *      that step;
 *   5. its name (/system/identity).
 * Each step is said, done or not; a step that fails stops those after it,
 * except the country and the name, which are told and passed. Nothing is
 * undone: every step is safe to make again ("Set it up" again). */

// Plan is what TakeOver sets; "" leaves a value as it is.
type Plan struct {
	Identity   string
	SSID       string
	Passphrase string
	// Country is RouterOS's name for it ("Netherlands"): CountryName of a code.
	Country string
	// Width is 5 GHz's (MaxWidth80); "" leaves it.
	Width string
}

// Step is one thing TakeOver did, or could not do (Problem).
type Step struct {
	Title   string `json:"title"`
	Detail  string `json:"detail,omitempty"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// ErrOldWireless is an AP with RouterOS's older wireless package: the panel sets none of its Wi-Fi.
var ErrOldWireless = errors.New("it runs RouterOS's older wireless package, whose Wi-Fi the panel doesn't set up: set its networks in its own settings")

// refusal is an AP's error in words.
func refusal(err error) string {
	var e *Error
	if errors.As(err, &e) {
		w := strings.TrimSpace(e.Detail + " " + e.Message)
		if w == "" {
			w = e.Error()
		}
		return "The access point refused it: " + w
	}
	return "The access point didn't answer: " + err.Error()
}

// TakeOver sets a new AP up as the panel's access point (above).
func (c *Client) TakeOver(ctx context.Context, p Plan) ([]Step, error) {
	var steps []Step
	pkg := ""
	var ifs []Item
	for _, try := range []string{"wifi", "wifiwave2", "wireless"} {
		got, err := c.Items(ctx, Base(try))
		if err == nil {
			pkg, ifs = try, got
			break
		}
		if !notThere(err) {
			return nil, err
		}
	}
	switch pkg {
	case "":
		return nil, errors.New("it has no Wi-Fi package installed")
	case "wireless":
		return nil, ErrOldWireless
	}
	base := Base(pkg)

	// 1. CAP mode.
	datapath := ""
	if capm, err := c.One(ctx, base+"/cap"); err == nil {
		datapath = capm["slaves-datapath"]
		if capm.Bool("enabled") {
			if err := c.Do(ctx, http.MethodPost, base+"/cap/set", map[string]string{"enabled": "no"}, nil); err != nil {
				steps = append(steps, Step{Title: "Took the Wi-Fi back from waiting mode", Problem: refusal(err)})
				return steps, nil
			}
			steps = append(steps, Step{Title: "Took the Wi-Fi back from waiting mode", OK: true,
				Detail: "It was waiting for a central controller to switch its Wi-Fi on."})
		}
	}

	// 2. Each radio's own network, its manager and its bridge.
	bands := map[string]string{}
	if rs, err := c.Items(ctx, base+"/radio"); err == nil {
		for _, rd := range rs {
			bands[strings.ToUpper(rd["radio-mac"])] = rd["bands"]
		}
	}
	bandOf := func(it Item) string {
		if b := bandWord(it["channel.band"]); b != "" {
			return b
		}
		for _, k := range []string{"radio-mac", "mac-address"} {
			if b := bandWord(bands[strings.ToUpper(it[k])]); b != "" {
				return b
			}
		}
		return "" // not by its name: wifi1 is 5 GHz on some models and 2.4 on others
	}
	var mains []Item
	for _, it := range ifs {
		if it["master-interface"] == "" {
			mains = append(mains, it)
		}
	}
	if len(mains) == 0 {
		return append(steps, Step{Title: "Its Wi-Fi", Problem: "It has no Wi-Fi radios."}), nil
	}
	ports := map[string]bool{}
	bridge := ""
	if datapath == "" {
		if ps, err := c.Items(ctx, "/interface/bridge/port"); err == nil {
			for _, pt := range ps {
				ports[pt["interface"]] = true
			}
		}
		if bs, err := c.Items(ctx, "/interface/bridge"); err == nil && len(bs) == 1 {
			bridge = bs[0]["name"]
		}
	}
	var names []string
	for _, it := range mains {
		vals := map[string]string{"disabled": "false"}
		if m := it["configuration.manager"]; m != "" && m != "local" {
			vals["configuration.manager"] = "local"
		}
		if datapath != "" && it["datapath"] == "" && it["datapath.bridge"] == "" {
			vals["datapath"] = datapath
		}
		if p.SSID != "" {
			vals["configuration.ssid"] = p.SSID
			vals["configuration.mode"] = "ap"
		}
		if p.Passphrase != "" {
			vals["security.passphrase"] = p.Passphrase
			vals["security.authentication-types"] = "wpa2-psk,wpa3-psk"
		}
		if p.Width != "" && bandOf(it) == "5" {
			vals["channel.width"] = p.Width
		}
		if err := c.Do(ctx, http.MethodPatch, base+"/"+itemID(it[".id"]), vals, nil); err != nil {
			steps = append(steps, Step{Title: "Its Wi-Fi: " + it["name"], Problem: refusal(err)})
			return steps, nil
		}
		if datapath == "" && it["datapath"] == "" && it["datapath.bridge"] == "" && !ports[it["name"]] && bridge != "" {
			if err := c.Do(ctx, http.MethodPut, "/interface/bridge/port", map[string]string{"bridge": bridge, "interface": it["name"]}, nil); err != nil {
				steps = append(steps, Step{Title: "Its Wi-Fi on the home network", Problem: refusal(err)})
				return steps, nil
			}
		}
		b := bandOf(it)
		if b != "" {
			names = append(names, b+" GHz")
		} else {
			names = append(names, it["name"])
		}
	}
	detail := strings.Join(names, " and ")
	if p.SSID != "" {
		detail = p.SSID + " · " + detail
	}
	if p.Width != "" {
		detail += " · 5 GHz at most " + strings.TrimSuffix(p.Width[strings.LastIndex(p.Width, "/")+1:], "mhz") + " MHz wide"
	}
	title := "Wi-Fi switched on"
	if p.SSID != "" {
		title = "Wi-Fi name and password"
	}
	steps = append(steps, Step{Title: title, OK: true, Detail: detail})

	// 4. The country, on its own.
	if p.Country != "" {
		var bad error
		for _, it := range mains {
			if err := c.Do(ctx, http.MethodPatch, base+"/"+itemID(it[".id"]), map[string]string{"configuration.country": p.Country}, nil); err != nil {
				bad = err
			}
		}
		if bad != nil {
			steps = append(steps, Step{Title: "Country: " + p.Country, Problem: refusal(bad) + ". Its Wi-Fi works; set its country in its own settings."})
		} else {
			steps = append(steps, Step{Title: "Country: " + p.Country, OK: true, Detail: "It decides which channels it may use."})
		}
	}

	// 5. Its name.
	if p.Identity != "" {
		if err := c.Do(ctx, http.MethodPost, "/system/identity/set", map[string]string{"name": p.Identity}, nil); err != nil {
			steps = append(steps, Step{Title: "Its name: " + p.Identity, Problem: refusal(err)})
		} else {
			steps = append(steps, Step{Title: "Its name: " + p.Identity, OK: true})
		}
	}
	return steps, nil
}

/* countryNames are RouterOS's names for the countries a panel's Wi-Fi page
 * may say, by their two-letter codes. RouterOS takes a name, the panel's
 * Wi-Fi a code; a code not here is not set (the step says so). */
var countryNames = map[string]string{
	"AT": "Austria", "AU": "Australia", "BE": "Belgium", "BG": "Bulgaria", "CA": "Canada", "CH": "Switzerland",
	"CY": "Cyprus", "CZ": "Czech Republic", "DE": "Germany", "DK": "Denmark", "EE": "Estonia", "ES": "Spain",
	"FI": "Finland", "FR": "France", "GB": "United Kingdom", "GR": "Greece", "HR": "Croatia", "HU": "Hungary",
	"IE": "Ireland", "IS": "Iceland", "IT": "Italy", "LT": "Lithuania", "LU": "Luxembourg", "LV": "Latvia",
	"MT": "Malta", "NL": "Netherlands", "NO": "Norway", "NZ": "New Zealand", "PL": "Poland", "PT": "Portugal",
	"RO": "Romania", "SE": "Sweden", "SI": "Slovenia", "SK": "Slovakia", "TR": "Turkey", "US": "United States",
}

// CountryName is RouterOS's name for a two-letter code, or "".
func CountryName(code string) string { return countryNames[strings.ToUpper(code)] }
