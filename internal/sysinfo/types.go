// Package sysinfo holds the shape of one sample of host state.
//
// Only the types are left. The collector that filled them from OpenBSD's base
// utilities was removed at 0.98.0; internal/linuxsysinfo fills the same Report
// from /proc, and the dashboard, the System card and the OpenAPI description
// all read this one shape rather than a second near-identical struct.
//
// Every collector can fail independently, and a failure is reported rather
// than smoothed into a zero. A panel that confidently displays "0 MB free"
// because it could not parse vmstat is worse than one that says it does not
// know: the first is a lie you act on, the second is a bug you fix.
package sysinfo

import "time"

// Report is one complete sample of host state.
type Report struct {
	Host   Host      `json:"host"`
	CPU    *CPU      `json:"cpu,omitempty"`
	Memory *Memory   `json:"memory,omitempty"`
	Swap   *Swap     `json:"swap,omitempty"`
	Disks  []Disk    `json:"disks,omitempty"`
	Load   []float64 `json:"load,omitempty"`
	// Sensors are the processor's temperature and a Raspberry Pi's throttling (1.144.0).
	Sensors *Sensors `json:"sensors,omitempty"`
	// Hardware is what is in the box (1.148.0): memory, storage, ports.
	Hardware *Hardware `json:"hardware,omitempty"`
	TS       time.Time `json:"ts"`
	// Unavailable maps a collector name to why it could not be read.
	Unavailable map[string]string `json:"unavailable,omitempty"`
}

type Host struct {
	Hostname  string     `json:"hostname"`
	OS        string     `json:"os"`
	Release   string     `json:"release"`
	Machine   string     `json:"machine"`
	Model     string     `json:"model,omitempty"`
	NCPU      int        `json:"ncpu"`
	BootTime  *time.Time `json:"boot_time,omitempty"`
	UptimeSec int64      `json:"uptime_sec,omitempty"`
}

// CPU holds percentages of total time since the previous sample.
type CPU struct {
	User float64 `json:"user"`
	Nice float64 `json:"nice"`
	Sys  float64 `json:"sys"`
	Spin float64 `json:"spin"`
	Intr float64 `json:"intr"`
	Idle float64 `json:"idle"`
	Busy float64 `json:"busy"`
}

type Memory struct {
	TotalBytes  uint64  `json:"total_bytes"`
	FreeBytes   uint64  `json:"free_bytes"`
	ActiveBytes uint64  `json:"active_bytes"`
	UsedBytes   uint64  `json:"used_bytes"`
	UsedPct     float64 `json:"used_pct"`
}

type Swap struct {
	TotalBytes uint64  `json:"total_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	UsedPct    float64 `json:"used_pct"`
}

type Disk struct {
	Filesystem string  `json:"filesystem"`
	MountPoint string  `json:"mount_point"`
	TotalBytes uint64  `json:"total_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	AvailBytes uint64  `json:"avail_bytes"`
	UsedPct    float64 `json:"used_pct"`
	/* ReadOnly: mounted read-only (1.165.0) -- for the machine's own
	 * disks, what the kernel does when it can no longer trust the card
	 * or the disk under it. Errors and LastError: the errors ext4 has
	 * counted on it and when the last was (unix seconds), kept on the
	 * disk until a check repairs it; none for other filesystems. */
	ReadOnly  bool  `json:"read_only,omitempty"`
	Errors    int   `json:"errors,omitempty"`
	LastError int64 `json:"last_error,omitempty"`
}

// Sensor is one reading from the hw.sensors tree.
type Sensor struct {
	Device string `json:"device"`
	Name   string `json:"name"`
	Value  string `json:"value"`
	Label  string `json:"label,omitempty"`
	Status string `json:"status,omitempty"`
}

// Service is one system service.
//
// Nothing fills this on Linux -- linuxsysinfo names services in
// Unavailable; the panel's own services are read by the broker's
// core.services.state (1.207.0) instead. The comment on Daemon below
// describes OpenBSD's rcctl(8), which this was written against.
type Service struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Failed  bool   `json:"failed"`
	// Daemon distinguishes a service with a process from one of OpenBSD's
	// special entries -- pf, check_quotas, library_aslr and friends -- which
	// /etc/rc applies at boot and which have nothing to check afterwards.
	// rcctl reports them as enabled and lists them under neither started nor
	// stopped, so calling them "stopped" is a claim it never made. On a
	// firewall panel, "pf: stopped" is the worst possible place to invent one.
	Daemon bool `json:"daemon"`
}

/* Sensors is what the machine says of its own heat (1.144.0): the
 * processor's temperature, from the thermal zone that names the CPU (else
 * the hottest), and on a Raspberry Pi what its firmware says it is doing
 * about heat and power right now. */
type Sensors struct {
	Celsius   *float64   `json:"celsius,omitempty"`
	Zone      string     `json:"zone,omitempty"`
	Throttled *Throttled `json:"throttled,omitempty"`
}

// Throttled is a Raspberry Pi's get_throttled, its "now" bits.
type Throttled struct {
	UnderVoltage bool   `json:"under_voltage"`
	Capped       bool   `json:"capped"`
	Throttled    bool   `json:"throttled"`
	SoftLimit    bool   `json:"soft_limit"`
	Raw          string `json:"raw"`
}

/* Hardware is what is in the box (1.148.0), for the Machine card. */
type Hardware struct {
	Memory  *HWMemory   `json:"memory,omitempty"`
	Storage []HWStorage `json:"storage,omitempty"`
	Ports   []HWPort    `json:"ports,omitempty"`
}

// HWMemory is how much there is and, when it can be told, what kind.
type HWMemory struct {
	TotalBytes uint64 `json:"total_bytes"`
	// Kind is "LPDDR4-3200", or "DDR4-3200, 2 x 8 GB SODIMM"; "" not known.
	Kind string `json:"kind,omitempty"`
}

// HWStorage is one disk.
type HWStorage struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // SD card, eMMC, NVMe SSD, SSD, hard disk, USB drive...
	SizeBytes uint64 `json:"size_bytes"`
	Model     string `json:"model,omitempty"`
	Link      string `json:"link,omitempty"` // "USB 3, 5 Gb/s", "PCIe 8.0 GT/s x4"
	System    bool   `json:"system,omitempty"`
}

// HWPort is one network port that is hardware.
type HWPort struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // Ethernet, Wi-Fi
	Driver string `json:"driver,omitempty"`
	Bus    string `json:"bus,omitempty"` // USB, for an adapter
	Up     bool   `json:"up"`
	// SpeedMbps is the link's speed now, 0 when down or not said.
	SpeedMbps int `json:"speed_mbps,omitempty"`
	// Supported are the speeds it can link at, Mb/s, slowest first.
	Supported []int `json:"supported,omitempty"`
}
