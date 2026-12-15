package main

import (
	"testing"
	"time"

	"panel/internal/linuxnetinfo"
)

func reading(at time.Time, in, out uint64, devs map[string]devReading) pulseReading {
	r := pulseReading{At: at, Iface: "wan0", In: in, Out: out, IfaceOK: true, Conns: 10, ConnsMax: 65536, ConnsOK: true, Devices: devs}
	for mac := range devs {
		r.Clients = append(r.Clients, clientView{Client: linuxnetinfo.Client{MAC: mac}})
	}
	return r
}

/* The hour, a reading at a time (1.124.0): every series one value a
 * reading, aligned, newest last; a counter that went back is a gap, not
 * a negative rate nor a zero; a device new to the hour starts with gaps;
 * one gone gets gaps, and is forgotten after the hour. */
func TestPulseRecord(t *testing.T) {
	p := newPulse(5)
	t0 := time.Unix(1_800_000_000, 0)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * pulseEvery) }

	p.record(reading(at(0), 1000, 100, map[string]devReading{"aa": {In: 0, Out: 0, Counted: true, Conns: 3}}))
	p.record(reading(at(1), 11000, 600, map[string]devReading{"aa": {In: 5000, Out: 200, Counted: true, Conns: 4}}))

	if got := p.down; len(got) != 2 || got[0] != pulseMissing || got[1] != 1000 {
		t.Fatalf("line down %v, want [-1 1000] (10000 bytes in 10 s)", got)
	}
	if p.up[1] != 50 {
		t.Errorf("line up %v", p.up)
	}
	if s := p.devices["aa"]; s.down[1] != 500 || s.up[1] != 20 || s.conns != 4 {
		t.Errorf("device aa: %+v", s)
	}

	// A new device: gaps before it, aligned with the line.
	p.record(reading(at(2), 21000, 700, map[string]devReading{
		"aa": {In: 6000, Out: 300, Counted: true}, "bb": {In: 50, Out: 5, Counted: true, Conns: 1}}))
	if s := p.devices["bb"]; len(s.down) != len(p.down) || s.down[0] != pulseMissing || s.down[2] != pulseMissing {
		t.Errorf("new device bb not aligned or not gapped: %v (line %v)", s.down, p.down)
	}

	// Accounting reinstalled: aa's counter goes back -- a gap, not a negative.
	p.record(reading(at(3), 31000, 800, map[string]devReading{
		"aa": {In: 10, Out: 1, Counted: true}, "bb": {In: 1050, Out: 6, Counted: true, Conns: 2}}))
	if s := p.devices["aa"]; s.down[len(s.down)-1] != pulseMissing {
		t.Errorf("a counter that went back was not a gap: %v", s.down)
	}
	if s := p.devices["bb"]; s.down[len(s.down)-1] != 100 {
		t.Errorf("bb: %v", s.down)
	}

	// The uplink changed: the line's next value is a gap.
	// (Counters higher than the old uplink's: a gap because it is another
	// interface, not because a number went back.)
	r := reading(at(4), 90000, 9000, map[string]devReading{"aa": {In: 20, Out: 2, Counted: true}})
	r.Iface = "lan1"
	p.record(r)
	if p.down[len(p.down)-1] != pulseMissing {
		t.Errorf("a new uplink's first value was not a gap: %v", p.down)
	}
	// bb is gone from this reading: a gap, connections 0, still kept.
	if s := p.devices["bb"]; s == nil || s.down[len(s.down)-1] != pulseMissing || s.conns != 0 {
		t.Errorf("an absent device: %+v", s)
	}
	// Kept to the hour (5 here).
	if len(p.down) != 5 || len(p.devices["aa"].down) != 5 {
		t.Errorf("lengths %d %d, want 5", len(p.down), len(p.devices["aa"].down))
	}
	p.record(reading(at(5), 100000, 10000, map[string]devReading{"aa": {In: 30, Out: 3, Counted: true}}))
	if len(p.down) != 5 {
		t.Errorf("the line grew past the hour: %d", len(p.down))
	}

	// Gone for longer than the hour: forgotten.
	p.record(reading(at(12), 200000, 20000, map[string]devReading{"aa": {In: 40, Out: 4, Counted: true}}))
	if _, ok := p.devices["bb"]; ok {
		t.Error("a device unseen for longer than the hour was kept")
	}

	// Unmeasured (no accounting) is a gap too.
	p.record(reading(at(13), 300000, 30000, map[string]devReading{"aa": {Conns: 2}}))
	if s := p.devices["aa"]; s.down[len(s.down)-1] != pulseMissing {
		t.Errorf("an unmeasured device got a rate: %v", s.down)
	}
}

// What /pulse serves: the devices of the last reading with their hour, copies.
func TestPulseView(t *testing.T) {
	p := newPulse(10)
	if v := p.view(); v["unavailable"] == nil {
		t.Errorf("before the first reading: %v", v)
	}
	t0 := time.Unix(1_800_000_000, 0)
	p.record(reading(t0, 0, 0, map[string]devReading{"aa": {Counted: true, Conns: 7}}))
	p.record(reading(t0.Add(pulseEvery), 10000, 0, map[string]devReading{"aa": {In: 100, Counted: true, Conns: 9}}))
	v := p.view()
	devs := v["devices"].([]pulseDevice)
	if len(devs) != 1 || devs[0].MAC != "aa" || devs[0].Conns != 9 || len(devs[0].Down) != 2 || devs[0].Down[1] != 10 {
		t.Fatalf("devices: %+v", devs)
	}
	line := v["line"].(map[string]any)
	if d := line["down"].([]float64); len(d) != 2 || d[1] != 1000 || line["connections_max"] != 65536 {
		t.Errorf("line: %v", line)
	}
	devs[0].Down[1] = 42
	if p.devices["aa"].down[1] == 42 {
		t.Error("the view shares its slices with the hour")
	}
	if v["every"] != 10 {
		t.Errorf("every: %v", v["every"])
	}
}
