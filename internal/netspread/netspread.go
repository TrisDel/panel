/* Package netspread spreads the network ports' work over the processor's
 * cores (1.200.0).
 *
 * On Debian nothing does it: every port's interrupt lands on core 0, and
 * with it receiving, the firewall, connection tracking, the traffic
 * counting and CAKE. The operator's NanoPi R5S showed it in top -- core 0
 * at 100% softirq, cores 1 to 3 idle -- and a 909 Mb/s line gave 200
 * through the router with sharing on, and less than the line with it off.
 * His port interrupts moved by hand to cores 1 and 2, and the receiving
 * spread over cores 1 to 3 (RPS): the line's full speed unshaped, and 750
 * of the 818 shaped to with CAKE both ways.
 *
 * So: each port with a device behind it (not a bridge, a VLAN or the
 * shaping's IFB) gets a core of its own for its interrupts, cores 1
 * upwards in the order of their names, round again when there are more
 * ports than cores; a port with several queues spreads them from there.
 * And each port's receive queues hand their packets to every core but 0
 * (RPS), core 0 keeping what the rest of the machine does. A one-core
 * machine is left alone; on two cores both get the packets.
 *
 * Written only where it differs from what is there, so it can be asked
 * again every minute: an interface brought down and up asks for its
 * interrupt again, and may come back on core 0. */
package netspread

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Plan is what to write: each interrupt's core, and each receive queue's cores (a hex mask).
type Plan struct {
	IRQ map[int]int       // interrupt -> core
	RPS map[string]string // /sys/class/net/<port>/queues/rx-N/rps_cpus -> mask
}

/* Compute is the plan for ncpu cores, the ports (sorted), /proc/interrupts
 * as read, and each port's receive queues' rps_cpus paths. */
func Compute(ncpu int, ports []string, interrupts string, queues map[string][]string) Plan {
	p := Plan{IRQ: map[int]int{}, RPS: map[string]string{}}
	if ncpu < 2 {
		return p
	}
	irqs := irqsOf(interrupts, ports)
	spare := ncpu - 1 // cores 1..ncpu-1
	for i, port := range ports {
		for j, irq := range irqs[port] {
			p.IRQ[irq] = 1 + (i+j)%spare
		}
	}
	if ncpu <= 32 {
		mask := uint64(1)<<ncpu - 1
		if ncpu >= 3 {
			mask &^= 1 // not core 0
		}
		for _, port := range ports {
			for _, q := range queues[port] {
				p.RPS[q] = strconv.FormatUint(mask, 16)
			}
		}
	}
	return p
}

/* irqsOf finds each port's interrupts in /proc/interrupts: the lines whose
 * last field is the port's name, or its name and a queue ("lan1-0",
 * "lan1-rx-0"), in the order they are listed. */
func irqsOf(interrupts string, ports []string) map[string][]int {
	out := map[string][]int{}
	for _, line := range strings.Split(interrupts, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(f[0], ":"))
		if err != nil {
			continue
		}
		name := f[len(f)-1]
		for _, port := range ports {
			if name == port || strings.HasPrefix(name, port+"-") {
				out[port] = append(out[port], n)
			}
		}
	}
	return out
}

// Read is what Compute needs from a machine: sysRoot is /sys, procRoot /proc.
func Read(sysRoot, procRoot string) (ports []string, interrupts string, queues map[string][]string, err error) {
	b, err := os.ReadFile(filepath.Join(procRoot, "interrupts"))
	if err != nil {
		return nil, "", nil, err
	}
	entries, err := os.ReadDir(filepath.Join(sysRoot, "class", "net"))
	if err != nil {
		return nil, "", nil, err
	}
	queues = map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		dir := filepath.Join(sysRoot, "class", "net", name)
		// A port has hardware behind it; a bridge, a VLAN, a tunnel or an IFB has none.
		if _, err := os.Stat(filepath.Join(dir, "device")); err != nil {
			continue
		}
		ports = append(ports, name)
		qs, _ := filepath.Glob(filepath.Join(dir, "queues", "rx-*", "rps_cpus"))
		sort.Strings(qs)
		queues[name] = qs
	}
	sort.Strings(ports)
	return ports, string(b), queues, nil
}

/* Apply writes what differs: procRoot is /proc. It says what it changed,
 * and the first thing it could not write. */
func Apply(procRoot string, p Plan) (changed []string, err error) {
	irqs := make([]int, 0, len(p.IRQ))
	for irq := range p.IRQ {
		irqs = append(irqs, irq)
	}
	sort.Ints(irqs)
	note := func(e error) {
		if err == nil {
			err = e
		}
	}
	for _, irq := range irqs {
		path := filepath.Join(procRoot, "irq", strconv.Itoa(irq), "smp_affinity_list")
		want := strconv.Itoa(p.IRQ[irq])
		if cur, e := os.ReadFile(path); e == nil && strings.TrimSpace(string(cur)) == want {
			continue
		}
		if e := os.WriteFile(path, []byte(want+"\n"), 0o644); e != nil {
			note(fmt.Errorf("interrupt %d to core %s: %w", irq, want, e))
			continue
		}
		changed = append(changed, fmt.Sprintf("interrupt %d on core %s", irq, want))
	}
	paths := make([]string, 0, len(p.RPS))
	for q := range p.RPS {
		paths = append(paths, q)
	}
	sort.Strings(paths)
	for _, q := range paths {
		want := p.RPS[q]
		if cur, e := os.ReadFile(q); e == nil && sameMask(string(cur), want) {
			continue
		}
		if e := os.WriteFile(q, []byte(want+"\n"), 0o644); e != nil {
			note(fmt.Errorf("%s: %w", q, e))
			continue
		}
		changed = append(changed, fmt.Sprintf("%s to cores %s", portQueue(q), want))
	}
	return changed, err
}

// sameMask compares two hex core masks as the kernel prints them ("0000000e", "00000000,0000000e").
func sameMask(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), "0")
		if s == "" {
			return "0"
		}
		return strings.ToLower(s)
	}
	return norm(a) == norm(b)
}

// portQueue is "lan1 rx-0" for a queue's rps_cpus path.
func portQueue(path string) string {
	q := filepath.Base(filepath.Dir(path))
	port := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	return port + " " + q
}
