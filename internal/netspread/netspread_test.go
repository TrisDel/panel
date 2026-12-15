package netspread

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The operator's R5S, as /proc/interrupts showed it (1.200.0).
const r5s = `           CPU0       CPU1       CPU2       CPU3
 64:   84091207     135115          0          0     GICv3  59 Level     wan0
 65:          0          0          0          0     GICv3  56 Level     wan0
 71:  141896815          0     500463          0  MBI-PCI-MSIX-0000:01:00.0   0 Edge      lan1
 73:          0          0          0          0  MBI-PCI-MSIX-0001:01:00.0   0 Edge      lan2
 80:          5          0          0          0     GICv3  80 Level     wlan0-thing
IPI0:      1234       1234       1234       1234       Rescheduling interrupts
`

func TestTheR5SIsSpread(t *testing.T) {
	ports := []string{"lan1", "lan2", "wan0"}
	queues := map[string][]string{"lan1": {"/s/lan1/queues/rx-0/rps_cpus"}, "wan0": {"/s/wan0/queues/rx-0/rps_cpus"}}
	p := Compute(4, ports, r5s, queues)
	// lan1 core 1, lan2 core 2, wan0 core 3 -- its second interrupt on core 1.
	if want := map[int]int{71: 1, 73: 2, 64: 3, 65: 1}; !reflect.DeepEqual(p.IRQ, want) {
		t.Errorf("interrupts: %v", p.IRQ)
	}
	if want := map[string]string{"/s/lan1/queues/rx-0/rps_cpus": "e", "/s/wan0/queues/rx-0/rps_cpus": "e"}; !reflect.DeepEqual(p.RPS, want) {
		t.Errorf("rps: %v", p.RPS)
	}
	if p := Compute(1, ports, r5s, queues); len(p.IRQ)+len(p.RPS) != 0 {
		t.Errorf("one core: %+v", p)
	}
	if p := Compute(2, ports, r5s, queues); p.IRQ[71] != 1 || p.RPS["/s/lan1/queues/rx-0/rps_cpus"] != "3" {
		t.Errorf("two cores: %+v", p)
	}
	// Queues named for the port ("lan1-0") are its; another port with the name as a prefix is not.
	q := irqsOf(" 90: 0 0 MSI lan1-0\n 91: 0 0 MSI lan1-1\n 92: 0 0 MSI lan10\n", []string{"lan1", "lan10"})
	if !reflect.DeepEqual(q["lan1"], []int{90, 91}) || !reflect.DeepEqual(q["lan10"], []int{92}) {
		t.Errorf("queues: %v", q)
	}
}

// Read finds the ports with hardware behind them; Apply writes what differs, and only that.
func TestReadAndApply(t *testing.T) {
	root := t.TempDir()
	sys, proc := filepath.Join(root, "sys"), filepath.Join(root, "proc")
	mk := func(path, body string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(body), 0o644)
	}
	mk(filepath.Join(proc, "interrupts"), r5s)
	for _, port := range []string{"wan0", "lan1"} {
		mk(filepath.Join(sys, "class/net", port, "device", "x"), "")
		mk(filepath.Join(sys, "class/net", port, "queues/rx-0/rps_cpus"), "0\n")
	}
	mk(filepath.Join(sys, "class/net/panelifb/queues/rx-0/rps_cpus"), "0\n") // no device: left alone
	mk(filepath.Join(proc, "irq/64/smp_affinity_list"), "0-3\n")
	mk(filepath.Join(proc, "irq/65/smp_affinity_list"), "0-3\n")
	mk(filepath.Join(proc, "irq/71/smp_affinity_list"), "0\n")
	ports, irqs, queues, err := Read(sys, proc)
	if err != nil || !reflect.DeepEqual(ports, []string{"lan1", "wan0"}) {
		t.Fatalf("%v %v", ports, err)
	}
	p := Compute(4, ports, irqs, queues)
	changed, err := Apply(proc, p)
	if err != nil || len(changed) != 5 {
		t.Fatalf("%v %v", changed, err)
	}
	got, _ := os.ReadFile(filepath.Join(proc, "irq/71/smp_affinity_list"))
	rps, _ := os.ReadFile(filepath.Join(sys, "class/net/wan0/queues/rx-0/rps_cpus"))
	if string(got) != "1\n" || string(rps) != "e\n" {
		t.Errorf("written: %q %q", got, rps)
	}
	// The kernel prints the mask padded; that is the same mask, nothing to write.
	os.WriteFile(filepath.Join(sys, "class/net/wan0/queues/rx-0/rps_cpus"), []byte("0000000e\n"), 0o644)
	if changed, err := Apply(proc, p); err != nil || len(changed) != 0 {
		t.Errorf("again: %v %v", changed, err)
	}
}
