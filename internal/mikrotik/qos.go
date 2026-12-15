package mikrotik

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

/* The Wi-Fi queues follow the panel's priority (1.227.0). The operator,
 * 12 December 2026, asked whether a header of the panel's own on every
 * packet would let it prioritise better; told the panel already marks
 * each device's connections, and offered to check the marks reach the
 * Wi-Fi: "Sure".
 *
 * They did not. An access point picks a packet's Wi-Fi queue (WMM: voice,
 * video, best effort, background) by its qos-classifier, which is
 * "priority" by default: the priority the IP firewall or bridge filter
 * set, 0 for what only passes through. Every download went in best
 * effort, a High device's video call too. "dscp-high-3-bits" reads the
 * mark the panel puts on instead: AF41 (High) is video, CS1 (Low)
 * background, 0 best effort. MikroTik's manual: 802.11ac chips cannot;
 * the wAP ax's 802.11ax ones can.
 *
 * Set while the panel marks downloads (sharing the line on), and put back
 * when it stops -- only on the networks the panel set it on, so an
 * owner's own choice stays theirs. */

// The classifier values.
const (
	QoSByMark     = "dscp-high-3-bits"
	QoSByPriority = "priority"
	keyQoS        = "configuration.qos-classifier"
)

/* SyncQoS sets the classifier on each access-point network: byMark, or
 * back to priority on those listed in mine (the ones the panel set; the
 * caller keeps that list from what this returns). Says which it changed. */
func (c *Client) SyncQoS(ctx context.Context, pkg string, byMark bool, mine []string) ([]string, error) {
	if pkg != "wifi" && pkg != "wifiwave2" {
		return nil, errors.New("the panel does not change this access point's Wi-Fi: it runs RouterOS's older wireless package")
	}
	base := Base(pkg)
	ifs, err := c.Items(ctx, base)
	if err != nil {
		return nil, err
	}
	was := map[string]bool{}
	for _, m := range mine {
		was[m] = true
	}
	var changed []string
	for _, it := range ifs {
		if strings.HasPrefix(it["configuration.mode"], "station") {
			continue
		}
		have := it[keyQoS]
		if have == "" {
			have = QoSByPriority
		}
		want := have
		switch {
		case byMark:
			want = QoSByMark
		case have == QoSByMark && was[it["name"]]:
			want = QoSByPriority
		}
		if want == have {
			continue
		}
		if err := c.Do(ctx, http.MethodPatch, base+"/"+itemID(it[".id"]), map[string]string{keyQoS: want}, nil); err != nil {
			return changed, err
		}
		changed = append(changed, it["name"])
	}
	return changed, nil
}
