package backup

import (
	"encoding/json"
	"fmt"
	"strings"
)

/* Machine is what the appliance looks like NOW, for comparing a backup
 * against.
 *
 * Passed in rather than discovered here so this stays testable without a
 * kernel, and so the caller decides what counts as "the interfaces on this
 * machine" -- which is a question with more than one answer (does a down
 * interface count? a bridge?) and not one this package should settle.
 */
type Machine struct {
	Panel      string
	Host       string
	Interfaces []string
	LanIface   string
	Accounts   []string
	// Modules are the modules a person can switch, as they are here
	// (1.146.0). Empty leaves modules out of the comparison.
	Modules []ModuleNow
	// LanChoice is the LAN interface chosen in the preview, if one was.
	LanChoice string
}

/* Difference is one thing a restore would change or cannot do.
 *
 * `NeedsChoice` separates "you should know this" from "I cannot proceed
 * until you tell me". The distinction is the whole point of a preview: a
 * restore onto a different machine REPORTS and ASKS rather than refusing
 * or silently remapping, which was the decision taken before any of this
 * was built.
 */
type Difference struct {
	Kind        string   `json:"kind"`
	What        string   `json:"what"`
	Detail      string   `json:"detail"`
	NeedsChoice bool     `json:"needs_choice,omitempty"`
	Options     []string `json:"options,omitempty"`
}

/* Compare says what restoring this archive onto this machine would mean.
 *
 * It changes nothing. Everything it finds is reported for somebody to read
 * before deciding, which is where the safety in a restore lives: the
 * rollback window protects one subject at a time and a restore touches
 * several at once, so the preview is the part that has to be right.
 */
func Compare(c *Contents, m Machine) []Difference {
	var out []Difference
	if c == nil {
		return []Difference{{
			Kind: "unreadable", What: "the backup",
			Detail: "its contents could not be read",
		}}
	}

	/* A different machine. Not an obstacle by itself -- restoring onto
	 * replacement hardware is a legitimate and important thing to do --
	 * but it changes what the rest of this list means, so it is said
	 * first. */
	if c.Host != "" && m.Host != "" && c.Host != m.Host {
		out = append(out, Difference{
			Kind: "host", What: "this is a different machine",
			Detail: fmt.Sprintf("the backup was taken on %s and this is %s. "+
				"Anything below that mentions an interface is worth reading "+
				"twice.", c.Host, m.Host),
		})
	}

	if c.Panel != "" && m.Panel != "" && c.Panel != m.Panel {
		out = append(out, Difference{
			Kind: "version", What: "a different panel version",
			Detail: fmt.Sprintf("the backup is from %s and this panel is %s. "+
				"Settings the newer version added are not in the backup, and "+
				"the panel completes those from its defaults at startup the "+
				"same way it does after an upgrade.", c.Panel, m.Panel),
		})
	}

	/* THE ONE THAT MATTERS. `lan_iface = eth1` restored onto a box whose
	 * LAN is eth2 is the 1.55.9 gap arriving deliberately: DHCP stops, the
	 * firewall omits the five rules that name it, and nothing says why.
	 *
	 * Asked rather than refused or guessed. The panel knows which
	 * interfaces exist and can offer them; it does not know which one is
	 * the LAN on hardware it has not been told about, and a wrong guess
	 * costs somebody their network. */
	if lan := lanIfaceOf(c.PanelConf); lan != "" {
		if len(m.Interfaces) > 0 && !contains(m.Interfaces, lan) {
			out = append(out, Difference{
				Kind: "interface",
				What: "the LAN interface in the backup does not exist here",
				Detail: fmt.Sprintf("the backup serves its network on %s, and "+
					"this machine has no interface by that name. Choose which "+
					"one is the LAN, or the appliance will hand out no "+
					"addresses and forward nothing.", lan),
				NeedsChoice: true,
				Options:     m.Interfaces,
			})
		} else if m.LanIface != "" && lan != m.LanIface {
			out = append(out, Difference{
				Kind: "interface",
				What: "the LAN interface would change",
				Detail: fmt.Sprintf("this machine currently serves %s and the "+
					"backup says %s. Both exist here, so this is a change "+
					"rather than a problem -- but it moves DHCP and DNS onto "+
					"a different network.", m.LanIface, lan),
			})
		}
	}

	/* The internet's port (1.203.0, the operator moving his router to
	 * new hardware): a wan_iface this machine has no port by is asked,
	 * as the LAN is -- left, nothing is shared out of it and the home has
	 * no internet. "Whichever has the internet" is an answer. */
	if wan := wanIfaceOf(c.PanelConf); wan != "" && len(m.Interfaces) > 0 && !contains(m.Interfaces, wan) {
		out = append(out, Difference{
			Kind: "wan",
			What: "the internet port in the backup does not exist here",
			Detail: fmt.Sprintf("the backup reaches the internet through %s, and "+
				"this machine has no port by that name. Choose the one the modem "+
				"is on, or let panel use whichever one has the internet.", wan),
			NeedsChoice: true,
			Options:     append([]string{WanAuto}, m.Interfaces...),
		})
	}
	/* What comes with it for the household (1.203.0): said, so a restore
	 * onto a machine that has its own names and people is not a surprise. */
	if n := len(c.State); n > 0 || hasRecords(c.Accounts) {
		var what []string
		if hasRecords(c.Accounts) {
			what = append(what, "device names, people and their devices, places, and pause schedules and internet time")
		}
		for _, f := range StateFiles {
			if len(c.State[f.Name]) > 0 {
				what = append(what, f.Label)
			}
		}
		out = append(out, Difference{
			Kind: "household", What: "the household and its devices come with it",
			Detail: "these replace this machine's own: " + strings.Join(what, "; ") + ".",
		})
	}
	/* Accounts. Included in a backup by decision, and this is where the
	 * danger in that decision is handled: a restore replaces the accounts
	 * wholesale, so the preview names WHICH -- both the ones it overwrites
	 * and the ones it removes.
	 *
	 * Named rather than counted. "3 accounts will be replaced" is a number
	 * somebody accepts; "robin will be replaced and alice will be
	 * removed" is a sentence they check. */
	if len(c.Accounts) > 0 {
		in := usernamesOf(c.Accounts)
		var replaced, removed []string
		for _, u := range m.Accounts {
			if contains(in, u) {
				replaced = append(replaced, u)
			} else {
				removed = append(removed, u)
			}
		}
		if len(replaced) > 0 {
			out = append(out, Difference{
				Kind: "accounts", What: "accounts would be replaced",
				Detail: strings.Join(replaced, ", ") + " exist here and in the " +
					"backup. Their passwords and second factors become the " +
					"ones in the backup, which may not be the ones in use now.",
			})
		}
		if len(removed) > 0 {
			out = append(out, Difference{
				Kind: "accounts", What: "accounts would be removed",
				Detail: strings.Join(removed, ", ") + " exist here and are not " +
					"in the backup. A restore replaces the accounts as a set, " +
					"so they would no longer be able to sign in.",
			})
		}
		/* Nobody left who can get back in. Worth its own line, because
		 * the two above are things to notice and this is a reason to
		 * stop. */
		if len(in) == 0 {
			out = append(out, Difference{
				Kind: "accounts", What: "the backup contains no accounts",
				Detail: "restoring it would leave this appliance with no way " +
					"to sign in.",
			})
		}
	}

	out = append(out, compareModules(c, m)...)

	/* What the archive itself records as unread when it was made. A backup
	 * missing the VPN configuration looks exactly like a backup of a
	 * machine that had none, and only the archive knows which. */
	for what, why := range c.Missing {
		out = append(out, Difference{
			Kind: "incomplete", What: what + " is not in the backup",
			Detail: "it could not be read when the backup was made: " + why +
				". Restoring will leave this machine's copy as it is.",
		})
	}

	return out
}

// NeedsChoice reports whether anything in a comparison must be answered
// before a restore can proceed.
func NeedsChoice(diffs []Difference) bool {
	for _, d := range diffs {
		if d.NeedsChoice {
			return true
		}
	}
	return false
}

/* lanIfaceOf reads the LAN interface out of a panel.conf.
 *
 * A deliberately small parser: this needs one key, and pulling in the
 * config loader would mean the restore preview shares a failure mode with
 * the thing it is previewing. A line it cannot make sense of yields "",
 * which reports nothing rather than reporting something wrong.
 */
func lanIfaceOf(conf string) string {
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "lan_iface" {
			continue
		}
		return strings.TrimSpace(v)
	}
	return ""
}

// wanIfaceOf is the internet's port a panel.conf names (1.203.0); "" when it leaves it to the default route.
func wanIfaceOf(conf string) string {
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "wan_iface" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

/* WanAuto is the answer to the internet port's question that removes
 * wan_iface: the port with the default route is the internet's, as on a
 * machine nobody named one for. */
const WanAuto = "auto"

/* usernamesOf pulls the usernames out of the accounts blob.
 *
 * The blob is whatever panel-api exported, carried as raw JSON so this
 * package does not need the user schema. Only the username is read here,
 * and deliberately: a preview that unmarshalled the whole thing would be a
 * second place that has to be updated when an account gains a field.
 */
func usernamesOf(raw []byte) []string {
	var accounts []struct {
		Username string `json:"username"`
	}
	/* Since 1.203.0 the blob is {"users": [...], "records": {...}}: the
	 * accounts with the household's records beside them. An older
	 * backup's is the list alone. */
	var both struct {
		Users json.RawMessage `json:"users"`
	}
	if json.Unmarshal(raw, &both) == nil && len(both.Users) > 0 {
		raw = both.Users
	}
	if err := json.Unmarshal(raw, &accounts); err != nil {
		return nil
	}
	out := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if a.Username != "" {
			out = append(out, a.Username)
		}
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// hasRecords says whether an accounts blob carries the household's records (1.203.0).
func hasRecords(raw []byte) bool {
	var both struct {
		Records json.RawMessage `json:"records"`
	}
	return json.Unmarshal(raw, &both) == nil && len(both.Records) > 0 && string(both.Records) != "null"
}
