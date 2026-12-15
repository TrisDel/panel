package server

import "testing"

// systemctl show of several units, as it prints them: blocks between blank lines.
func TestSystemctlShowIsRead(t *testing.T) {
	out := "Id=dnsmasq.service\nLoadState=loaded\nActiveState=active\nSubState=running\nNRestarts=0\n\n" +
		"Id=panel-networks-dns.service\nLoadState=loaded\nActiveState=activating\nSubState=auto-restart\nNRestarts=4220\n\n" +
		"Id=unbound.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nNRestarts=0\n"
	got := ParseSystemctlShow(out)
	if len(got) != 3 || got[1]["NRestarts"] != "4220" || got[1]["SubState"] != "auto-restart" || got[2]["LoadState"] != "not-found" {
		t.Fatalf("%v", got)
	}
}
