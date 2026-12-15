package modstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveOrder(t *testing.T) {
	off := File{Modules: map[string]Entry{"vpn": {Enabled: false}, "fw": {Enabled: false}}}
	cases := []struct {
		id           string
		base, forced bool
		f            File
		want         bool
		why          Why
	}{
		{"vpn", false, false, File{}, true, WhyDefault},
		{"vpn", false, false, off, false, WhyChosen},
		{"fw", true, false, off, true, WhyBase},
		{"fw", true, true, File{}, false, WhyForcedOff},
		{"vpn", false, true, File{Modules: map[string]Entry{"vpn": {Enabled: true}}}, false, WhyForcedOff},
	}
	for _, c := range cases {
		got, why := Resolve(c.id, c.base, c.forced, false, c.f)
		if got != c.want || why != c.why {
			t.Errorf("Resolve(%s base=%v forced=%v) = %v %s, want %v %s",
				c.id, c.base, c.forced, got, why, c.want, c.why)
		}
	}
}

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "state.json")
	f, err := Load(p)
	if err != nil || len(f.Modules) != 0 {
		t.Fatalf("a missing file should be empty and not an error: %v %v", f, err)
	}
	f.Modules["vpn"] = Entry{Enabled: false, By: "alice"}
	if err := Save(p, f); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || got.Modules["vpn"].By != "alice" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	os.WriteFile(p, []byte(`{"version":99,"modules":{}}`), 0o640)
	if _, err := Load(p); err == nil {
		t.Error("a file from a newer panel was read as if understood")
	}
}

// A module whose manifest says it starts off is off until somebody chooses
// (1.107.0): an upgrade that adds one must not switch it on.
func TestAModuleThatStartsOffIsOffUntilChosen(t *testing.T) {
	if on, why := Resolve("containers", false, false, true, File{}); on || why != WhyDefault {
		t.Errorf("unmentioned: %v %s", on, why)
	}
	f := File{Modules: map[string]Entry{"containers": {Enabled: true}}}
	if on, _ := Resolve("containers", false, false, true, f); !on {
		t.Error("switched on, it is still off")
	}
	if on, _ := Resolve("containers", true, false, true, File{}); !on {
		t.Error("base wins")
	}
}

// A Pi that had Media on has Apps on after the upgrade; one that chose Apps since keeps its choice.
func TestARenamedModuleKeepsItsChoice(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	os.WriteFile(p, []byte(`{"version":1,"modules":{"media":{"enabled":true,"by":"anna"}}}`), 0o640)
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if on, why := Resolve("apps", false, false, true, f); !on || why != WhyChosen || f.Modules["apps"].By != "anna" {
		t.Errorf("apps: %v %v %+v", on, why, f.Modules["apps"])
	}
	os.WriteFile(p, []byte(`{"version":1,"modules":{"media":{"enabled":true},"apps":{"enabled":false}}}`), 0o640)
	f, _ = Load(p)
	if on, _ := Resolve("apps", false, false, true, f); on {
		t.Error("Media's old choice overrode the one made for Apps")
	}
}

// modules_disabled = media keeps Apps off (review, 1.109.0).
func TestARenamedModuleTurnedOffInPanelConfIsOff(t *testing.T) {
	got := Disabled([]string{"vpn", "media"})
	if len(got) != 3 || got[2] != "apps" {
		t.Errorf("%v", got)
	}
}
