package linuxsysinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func zone(t *testing.T, root, name, typ, temp string) {
	t.Helper()
	d := filepath.Join(root, "class", "thermal", name)
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "type"), []byte(typ+"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "temp"), []byte(temp+"\n"), 0o644)
}

// The processor's temperature, its zone before a hotter other; a Pi's throttling; nothing where there is neither.
func TestSensors(t *testing.T) {
	if s := Sensors(t.TempDir()); s != nil {
		t.Errorf("a machine without sensors: %+v", s)
	}
	root := t.TempDir()
	zone(t, root, "thermal_zone0", "acpitz", "91000")
	zone(t, root, "thermal_zone1", "cpu-thermal", "61250")
	zone(t, root, "thermal_zone2", "broken", "nonsense")
	s := Sensors(root)
	if s == nil || s.Celsius == nil || *s.Celsius != 61.25 || s.Zone != "cpu-thermal" || s.Throttled != nil {
		t.Fatalf("%+v", s)
	}
	other := t.TempDir()
	zone(t, other, "thermal_zone0", "acpitz", "40000")
	zone(t, other, "thermal_zone1", "pch", "55000")
	if s := Sensors(other); s == nil || *s.Celsius != 55 {
		t.Errorf("no processor zone: the hottest: %+v", s)
	}
	fw := filepath.Join(root, "devices", "platform", "soc", "soc:firmware")
	os.MkdirAll(fw, 0o755)
	os.WriteFile(filepath.Join(fw, "get_throttled"), []byte("0x50005\n"), 0o644)
	s = Sensors(root)
	if th := s.Throttled; th == nil || !th.UnderVoltage || th.Capped || !th.Throttled || th.SoftLimit || th.Raw != "0x50005" {
		t.Errorf("throttled: %+v", th)
	}
}
