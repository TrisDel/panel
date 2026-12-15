package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

/* Pings for the net module's group (1.145.1, decision 220; 1.147.0,
 * decision 226).
 *
 * The net module measures the line's loss and delay by echoes (1.144.0),
 * from an unprivileged ICMP socket. Linux lets a group open one only when
 * net.ipv4.ping_group_range includes it, and its own default, "1 0",
 * includes no group at all; systemd's sysctl.d widens it on many systems,
 * not on the operator's Raspberry Pi. The raw socket it then tries needs
 * CAP_NET_RAW, which the net module does not hold.
 *
 * The operator chose the narrowest setting rather than give the net module
 * CAP_NET_RAW: at 1.145.1 "0 0", root's group, which the net module then
 * ran in; since 1.147.0 the net module's own account's group alone
 * (_panel-net), in the running kernel and in a file of the panel's own so
 * it holds after a restart. A range that already has the group is left as
 * it is; so is one somebody else set without it: it is a decision, and the
 * Health card says what it costs. The panel's own earlier "0 0" is the
 * panel's, and is moved to the new group. */

// PingGroupFile is the panel's own sysctl.d file for it.
const PingGroupFile = "90-panel-ping.conf"

/* EnsurePingGroup lets group gid send echoes; it says what it did, "" for
 * nothing. proc is /proc/sys/net/ipv4/ping_group_range, dir /etc/sysctl.d. */
func EnsurePingGroup(proc, dir string, gid int) (string, error) {
	b, err := os.ReadFile(proc)
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return "", fmt.Errorf("%s reads %q", proc, strings.TrimSpace(string(b)))
	}
	lo, err1 := strconv.ParseInt(f[0], 10, 64)
	hi, err2 := strconv.ParseInt(f[1], 10, 64)
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("%s reads %q", proc, strings.TrimSpace(string(b)))
	}
	if lo <= int64(gid) && int64(gid) <= hi {
		return "", nil
	}
	/* Widened only from no group at all, or from the panel's own: a range
	 * somebody else set is theirs. */
	_, ferr := os.Stat(filepath.Join(dir, PingGroupFile))
	if lo <= hi && ferr != nil {
		return "", nil
	}
	want := fmt.Sprintf("%d %d", gid, gid)
	if err := os.WriteFile(proc, []byte(want+"\n"), 0o644); err != nil {
		return "", err
	}
	body := "# Written by the panel (1.147.0): the net module measures the line's\n" +
		"# loss and delay with echoes from an unprivileged ICMP socket, which\n" +
		"# Linux allows only for the groups in this range. The net module's own\n" +
		"# account's group only.\n" +
		"net.ipv4.ping_group_range = " + want + "\n"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, PingGroupFile), []byte(body), 0o644); err != nil {
		return "", err
	}
	return "net.ipv4.ping_group_range was " + f[0] + " " + f[1] + ": set to " + want +
		", the net module's group, for its echoes", nil
}
