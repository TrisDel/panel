package nftusage

import (
	"strings"
	"testing"
	"time"
)

func TestRender(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	got, err := Render([]string{"AA:BB:CC:00:00:02", "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"}, "br-lan", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"table inet panel_usage { }\ndelete table inet panel_usage\n",
		"\tcounter u_aabbcc000001 { }\n\tcounter u_aabbcc000002 { }\n",
		"type filter hook forward priority 10; policy accept;",
		"\t\tiifname \"br-lan\" ether saddr aa:bb:cc:00:00:01 counter name \"u_aabbcc000001\"\n\t\tiifname \"br-lan\" ether saddr aa:bb:cc:00:00:02 counter name \"u_aabbcc000002\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "counter name") != 2 {
		t.Errorf("a device counted twice:\n%s", got)
	}
	again, _ := Render([]string{"aa:bb:cc:00:00:02", "aa:bb:cc:00:00:01"}, "br-lan", now)
	if again != got {
		t.Error("the same devices in another order render differently")
	}
	if any, _ := Render([]string{"aa:bb:cc:00:00:01"}, "", now); strings.Contains(any, "iifname") {
		t.Errorf("an interface with none given:\n%s", any)
	}
	for _, bad := range []string{"aa:bb:cc:00:00:0g", "aa:bb:cc:00:00:01; drop", "x"} {
		if _, err := Render([]string{bad}, "", now); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
	if _, err := Render(nil, `lan" accept`, now); err == nil {
		t.Error("an interface name that is not one taken")
	}
	if empty, err := Render(nil, "lan", now); err != nil || strings.Contains(empty, "ether saddr") || !strings.Contains(empty, "chain forward") {
		t.Errorf("no devices: %v\n%s", err, empty)
	}
}

func TestParse(t *testing.T) {
	out := `{"nftables":[{"metainfo":{"version":"1.0.6"}},
	{"counter":{"family":"inet","name":"u_aabbcc000001","table":"panel_usage","handle":1,"packets":340,"bytes":51234}},
	{"counter":{"family":"inet","name":"u_aabbcc000002","table":"panel_usage","handle":2,"packets":0,"bytes":0}},
	{"counter":{"family":"inet","name":"u_aabbcc000003","table":"other","handle":3,"packets":9,"bytes":9}}]}`
	got, err := Parse(out, []string{"AA:BB:CC:00:00:01", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:03"})
	if err != nil {
		t.Fatal(err)
	}
	if got["aa:bb:cc:00:00:01"] != (Count{340, 51234}) || got["aa:bb:cc:00:00:02"] != (Count{}) {
		t.Errorf("counts: %+v", got)
	}
	if _, ok := got["aa:bb:cc:00:00:03"]; ok || len(got) != 2 {
		t.Errorf("another table's counter read: %+v", got)
	}
	if _, err := Parse("not json", nil); err == nil {
		t.Error("nonsense read")
	}
}
