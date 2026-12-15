package wgconf

import (
	"fmt"
	"strconv"
	"strings"
)

/* Reading a wg-quick configuration.
 *
 * Adapted from the OpenBSD panel's parser, which existed to translate these
 * files into hostname.wg0. On Linux there is no translation to do -- this
 * *is* the native format -- so the same reader now serves a different
 * purpose: importing a configuration somebody was handed, so the panel can
 * hold it as a model, show it, and write it back out.
 *
 * The format is an INI with [Interface] and one [Peer] section per peer.
 * It is not quite an INI -- keys repeat, values are comma-separated lists,
 * and the casing people use varies -- so this reads it as what it is
 * rather than reaching for a general parser.
 *
 * Everything unrecognised is kept and reported rather than dropped. A file
 * with a field this does not understand is a file the panel should not
 * silently half-apply.
 *
 * # WHAT CHANGED FROM THE OPENBSD VERSION
 *
 * DNS is no longer a note. wg-quick sets the resolver itself, so on Linux
 * this field is carried and written rather than reported as something that
 * could not be honoured.
 *
 * The wg-quick hooks -- PreUp, PostUp, PreDown, PostDown -- are still
 * refused, and the reason is unchanged and not about the platform: they
 * run shell commands, and a panel that writes a file which runs commands
 * somebody pasted from the internet is a much larger decision than
 * importing a tunnel.
 */

// Parsed is a configuration and what could not be made sense of.
type Parsed struct {
	Config Config
	// Unread are lines that were not understood. A caller should refuse rather
	// than write a file missing something the person expected to be in it.
	Unread []string
	// Notes are things understood but not written, with the reason. DNS is the
	// one that matters.
	Notes []string
}

// Parse reads a wg-quick configuration.
func Parse(body string) (*Parsed, error) {
	out := &Parsed{}
	section := ""
	var peer *Peer

	for n, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.Trim(line, "[]"))
			if section == "peer" {
				out.Config.Peers = append(out.Config.Peers, Peer{})
				peer = &out.Config.Peers[len(out.Config.Peers)-1]
			}
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			out.Unread = append(out.Unread, fmt.Sprintf("line %d: %s", n+1, raw))
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)

		switch section {
		case "interface":
			if err := readInterface(&out.Config, out, key, value); err != nil {
				out.Unread = append(out.Unread, fmt.Sprintf("line %d: %s", n+1, raw))
			}
		case "peer":
			if peer == nil {
				out.Unread = append(out.Unread, fmt.Sprintf("line %d: %s", n+1, raw))
				continue
			}
			if err := readPeer(peer, key, value); err != nil {
				out.Unread = append(out.Unread, fmt.Sprintf("line %d: %s", n+1, raw))
			}
		default:
			out.Unread = append(out.Unread, fmt.Sprintf("line %d: %s", n+1, raw))
		}
	}

	if out.Config.PrivateKey == "" {
		return out, fmt.Errorf("no PrivateKey: this is not a configuration for this machine")
	}
	if len(out.Config.Peers) == 0 {
		return out, fmt.Errorf("no [Peer] section: there is nothing to connect to")
	}
	for i, p := range out.Config.Peers {
		if p.PublicKey == "" {
			return out, fmt.Errorf("peer %d has no PublicKey", i+1)
		}
	}
	return out, nil
}

func readInterface(c *Config, out *Parsed, key, value string) error {
	switch key {
	case "privatekey":
		c.PrivateKey = value
	case "address":
		c.Addresses = append(c.Addresses, splitList(value)...)
	case "listenport":
		n, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		c.ListenPort = n
	case "mtu":
		n, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		c.MTU = n
	case "dns":
		/* Written, unlike on OpenBSD.
		 *
		 * wg-quick replaces the system resolver while the tunnel is up,
		 * and on Linux wg-quick is what reads this file -- so the field is
		 * honoured rather than noted as lost. The OpenBSD panel had to
		 * report it because hostname.if(5) has no equivalent.
		 *
		 * One address kept, not a list: the model holds a single resolver
		 * because that is what the panel's own form offers, and silently
		 * keeping three from an import while the form shows one would make
		 * the two disagree.
		 */
		got := splitList(value)
		if len(got) > 0 {
			c.DNS = got[0]
		}
		if len(got) > 1 {
			out.Notes = append(out.Notes, fmt.Sprintf(
				"only the first resolver (%s) was kept; the panel holds one.", got[0]))
		}
	case "table":
		/* Table is NOT one of the hooks below, and grouping it with them
		 * was wrong.
		 *
		 * PostUp and the rest run shell commands, which is why a panel
		 * refuses to carry them. `Table` runs nothing: it says whether
		 * wg-quick installs routes. Refusing it meant an imported
		 * configuration that said `Table = off` -- which is what a
		 * provider doing split routing at their end sends -- came back
		 * rendered without it, and wg-quick started routing everything
		 * the moment the panel saved anything at all.
		 */
		c.PanelRoutes = strings.EqualFold(strings.TrimSpace(value), "off")

	case "preup", "postup", "predown", "postdown", "saveconfig", "fwmark":
		/* wg-quick's own hooks, which run shell commands.
		 *
		 * Still refused, and the reason has nothing to do with the
		 * platform: a panel that writes a file which runs commands
		 * somebody pasted from the internet is a much larger decision than
		 * importing a tunnel. Reported rather than dropped, so an imported
		 * configuration that depended on one does not appear to have been
		 * taken whole.
		 */
		out.Notes = append(out.Notes,
			fmt.Sprintf("%q runs a shell command and is not carried over.", key))
	default:
		return fmt.Errorf("unknown key")
	}
	return nil
}

func readPeer(p *Peer, key, value string) error {
	switch key {
	case "publickey":
		p.PublicKey = value
	case "presharedkey":
		p.PresharedKey = value
	case "endpoint":
		p.Endpoint = value
	case "allowedips":
		p.AllowedIPs = append(p.AllowedIPs, splitList(value)...)
	case "persistentkeepalive":
		n, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		p.Keepalive = n
	default:
		return fmt.Errorf("unknown key")
	}
	return nil
}

func splitList(v string) []string {
	out := []string{}
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
