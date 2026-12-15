package linuxsysinfo

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"panel/internal/sysinfo"
)

/* Sensors reads the processor's temperature and a Raspberry Pi's
 * throttling under sysRoot (1.144.0). Nil when there is neither: a
 * virtual machine has no thermal zone, and that is not a fault. */
func Sensors(sysRoot string) *sysinfo.Sensors {
	out := &sysinfo.Sensors{}
	zones, _ := filepath.Glob(filepath.Join(sysRoot, "class", "thermal", "thermal_zone*"))
	best, bestCPU := -1000.0, false
	for _, z := range zones {
		b, err := os.ReadFile(filepath.Join(z, "temp"))
		if err != nil {
			continue
		}
		milli, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || milli <= -50000 || milli > 150000 {
			continue
		}
		c := float64(milli) / 1000
		t, _ := os.ReadFile(filepath.Join(z, "type"))
		typ := strings.TrimSpace(string(t))
		isCPU := strings.Contains(strings.ToLower(typ), "cpu") || strings.Contains(typ, "x86_pkg_temp") || strings.Contains(typ, "soc")
		// The processor's own zone wins; among equals, the hottest.
		if (isCPU && !bestCPU) || (isCPU == bestCPU && c > best) {
			best, bestCPU, out.Zone = c, isCPU, typ
			v := c
			out.Celsius = &v
		}
	}
	for _, pattern := range []string{"devices/platform/soc/soc:firmware/get_throttled", "devices/platform/*/*firmware*/get_throttled",
		"devices/platform/*firmware*/get_throttled", "devices/platform/*/*/*firmware*/get_throttled"} {
		found, _ := filepath.Glob(filepath.Join(sysRoot, pattern))
		if len(found) == 0 {
			continue
		}
		b, err := os.ReadFile(found[0])
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(b))
		v, err := strconv.ParseUint(strings.TrimPrefix(raw, "0x"), 16, 32)
		if err != nil {
			continue
		}
		out.Throttled = &sysinfo.Throttled{UnderVoltage: v&1 != 0, Capped: v&2 != 0, Throttled: v&4 != 0, SoftLimit: v&8 != 0, Raw: raw}
		break
	}
	if out.Celsius == nil && out.Throttled == nil {
		return nil
	}
	return out
}
