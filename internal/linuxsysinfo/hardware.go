package linuxsysinfo

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"panel/internal/sysinfo"
)

/* What is in the box (1.148.0): the memory, the storage, the network ports,
 * for the Machine card. Read from /sys and /proc, which anybody may read --
 * the System module runs as an account of its own with no capability.
 *
 * The memory's kind is the one thing /sys does not say. A board's is known
 * from its model (every Raspberry Pi 4 has LPDDR4-3200); a PC's is in its
 * firmware's tables, which only root reads, so the master reads them at
 * start and hands the answer down (-memory; cmd/panel-masterd/dmi.go). */

// Hardware reads it; firmware is what the master read of the memory, or "".
func (s *Sampler) Hardware(firmware string) *sysinfo.Hardware {
	s.hwMu.Lock()
	defer s.hwMu.Unlock()
	if s.hw != nil && time.Since(s.hwAt) < time.Minute {
		return s.hw
	}
	hw := &sysinfo.Hardware{}
	if m, _, err := s.memory(); err == nil {
		hw.Memory = &sysinfo.HWMemory{TotalBytes: m.TotalBytes, Kind: firmware}
		if hw.Memory.Kind == "" {
			hw.Memory.Kind = boardMemory(s.boardModel())
		}
	}
	hw.Storage = s.storage()
	hw.Ports = s.ports()
	s.hw, s.hwAt = hw, time.Now()
	return hw
}

// hardwareState is the Sampler's cache of it: it changes when a disk is plugged in, not every five seconds.
type hardwareState struct {
	hwMu sync.Mutex
	hw   *sysinfo.Hardware
	hwAt time.Time
}

// boardModel is the device tree's model: a board's name, "" on a PC.
func (s *Sampler) boardModel() string {
	b, err := os.ReadFile(filepath.Join(s.procRoot, "device-tree", "model"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(b), "\x00"))
}

/* boardMemory is the memory a board is made with, from its model. Only
 * boards whose every version has the same kind: a guess shown as a fact is
 * worse than nothing. */
func boardMemory(model string) string {
	for _, b := range []struct{ prefix, kind string }{
		{"Raspberry Pi 5", "LPDDR4X-4267"},
		{"Raspberry Pi Compute Module 5", "LPDDR4X-4267"},
		{"Raspberry Pi 500", "LPDDR4X-4267"},
		{"Raspberry Pi 4", "LPDDR4-3200"},
		{"Raspberry Pi 400", "LPDDR4-3200"},
		{"Raspberry Pi Compute Module 4", "LPDDR4-3200"},
		{"Raspberry Pi 3", "LPDDR2"},
		{"Raspberry Pi Zero 2", "LPDDR2"},
		{"FriendlyElec NanoPi R5S", "LPDDR4X"},
		{"FriendlyElec NanoPi R5C", "LPDDR4X"},
		{"FriendlyElec NanoPi R6S", "LPDDR4X"},
		{"FriendlyElec NanoPi R6C", "LPDDR4X"},
		{"FriendlyElec NanoPi R4S", "LPDDR4"},
	} {
		if strings.HasPrefix(model, b.prefix) {
			return b.kind
		}
	}
	return ""
}

/* storage is each disk: not partitions, and not the kernel's own (loop,
 * ram, zram, device-mapper) or an eMMC's boot areas. */
func (s *Sampler) storage() []sysinfo.HWStorage {
	dir := filepath.Join(s.sysRoot, "block")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	system := s.systemDisk()
	var out []sysinfo.HWStorage
	for _, e := range entries {
		name := e.Name()
		if skipDisk(name) {
			continue
		}
		base := filepath.Join(dir, name)
		sectors, _ := strconv.ParseUint(readTrim(filepath.Join(base, "size")), 10, 64)
		if sectors == 0 {
			continue // a card reader with no card in it
		}
		d := sysinfo.HWStorage{Name: name, SizeBytes: sectors * 512, System: name == system}
		real, _ := filepath.EvalSymlinks(base)
		rotational := readTrim(filepath.Join(base, "queue", "rotational")) == "1"
		switch {
		case strings.HasPrefix(name, "mmcblk"):
			d.Kind = map[string]string{"SD": "SD card", "MMC": "eMMC"}[readTrim(filepath.Join(base, "device", "type"))]
			if d.Kind == "" {
				d.Kind = "memory card"
			}
			d.Model = readTrim(filepath.Join(base, "device", "name"))
		case strings.HasPrefix(name, "nvme"):
			d.Kind = "NVMe SSD"
			d.Model = readTrim(filepath.Join(base, "device", "model"))
			pci := filepath.Join(base, "device", "device")
			if sp := readTrim(filepath.Join(pci, "current_link_speed")); sp != "" {
				d.Link = "PCIe " + strings.TrimSuffix(sp, " PCIe")
				if w := readTrim(filepath.Join(pci, "current_link_width")); w != "" {
					d.Link += " x" + w
				}
			}
		default:
			d.Model = strings.TrimSpace(readTrim(filepath.Join(base, "device", "vendor")) + " " +
				readTrim(filepath.Join(base, "device", "model")))
			kind := "SSD"
			if rotational {
				kind = "hard disk"
			}
			if strings.Contains(real, "/usb") {
				/* "USB drive", not "USB hard disk" or "USB SSD" (1.148.1):
				 * a USB bridge says "rotational" for whatever is behind it --
				 * the operator's SanDisk Cruzer stick read as a hard disk. */
				d.Kind = "USB drive"
				d.Link = usbSpeed(real)
			} else if strings.Contains(real, "/virtio") || strings.HasPrefix(name, "vd") {
				d.Kind, d.Model = "virtual disk", "" // its "vendor" is a PCI id
			} else {
				d.Kind = kind
			}
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].System != out[j].System {
			return out[i].System
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func skipDisk(name string) bool {
	for _, p := range []string{"loop", "ram", "zram", "dm-", "md", "sr", "fd", "nbd"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return strings.Contains(name, "boot") || strings.HasSuffix(name, "rpmb")
}

// usbSpeed is the speed of the USB link a disk is on, from the nearest
// directory up its path that says one.
func usbSpeed(real string) string {
	for d := real; d != "/" && d != "."; d = filepath.Dir(d) {
		sp := readTrim(filepath.Join(d, "speed"))
		if sp == "" || !strings.Contains(filepath.Base(d), "-") {
			continue
		}
		switch sp {
		case "480":
			return "USB 2.0, 480 Mb/s"
		case "5000":
			return "USB 3, 5 Gb/s"
		case "10000":
			return "USB 3, 10 Gb/s"
		case "20000":
			return "USB 3, 20 Gb/s"
		}
		return "USB, " + sp + " Mb/s"
	}
	return ""
}

/* systemDisk is the disk the root filesystem is on: /dev/mmcblk0p2 is
 * mmcblk0's. */
func (s *Sampler) systemDisk() string {
	f, err := os.Open(filepath.Join(s.procRoot, "self", "mounts"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 2 || fs[1] != "/" || !strings.HasPrefix(fs[0], "/dev/") {
			continue
		}
		dev := strings.TrimPrefix(fs[0], "/dev/")
		/* The partition's directory sits in its disk's: /sys/class/block/
		 * mmcblk0p2 -> .../mmcblk0/mmcblk0p2. */
		if real, err := filepath.EvalSymlinks(filepath.Join(s.sysRoot, "class", "block", dev)); err == nil {
			if _, err := os.Stat(filepath.Join(real, "partition")); err == nil {
				return filepath.Base(filepath.Dir(real))
			}
			return filepath.Base(real)
		}
		return dev
	}
	return ""
}

// LinkModes says which speeds a port supports, in Mb/s; a test's to replace.
var LinkModes = ethtoolSpeeds

/* ports are the network ports that are hardware: each with a device
 * behind it, not a bridge, a tunnel or a container's. */
func (s *Sampler) ports() []sysinfo.HWPort {
	dir := filepath.Join(s.sysRoot, "class", "net")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []sysinfo.HWPort
	for _, e := range entries {
		name := e.Name()
		base := filepath.Join(dir, name)
		if _, err := os.Stat(filepath.Join(base, "device")); err != nil {
			continue
		}
		p := sysinfo.HWPort{Name: name, Kind: "Ethernet"}
		if _, err := os.Stat(filepath.Join(base, "wireless")); err == nil {
			p.Kind = "Wi-Fi"
		} else if _, err := os.Stat(filepath.Join(base, "phy80211")); err == nil {
			p.Kind = "Wi-Fi"
		}
		if drv, err := os.Readlink(filepath.Join(base, "device", "driver")); err == nil {
			p.Driver = filepath.Base(drv)
		}
		if real, _ := filepath.EvalSymlinks(base); strings.Contains(real, "/usb") {
			p.Bus = "USB"
		}
		up := readTrim(filepath.Join(base, "operstate")) == "up"
		if n, err := strconv.Atoi(readTrim(filepath.Join(base, "speed"))); err == nil && n > 0 && up {
			p.SpeedMbps = n
		}
		p.Up = up
		if p.Kind == "Ethernet" {
			if sp, err := LinkModes(name); err == nil {
				p.Supported = sp
			}
		}
		out = append(out, p)
	}
	return out
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

/* The ethtool request for a port's link modes. ETHTOOL_GLINKSETTINGS is a
 * "get" the kernel answers anybody; the older ETHTOOL_GSET is asked when a
 * driver does not have it. */
const (
	ethtoolGSET          = 0x1
	ethtoolGLINKSETTINGS = 0x4c
	siocETHTOOL          = 0x8946
)

// ifreq is struct ifreq with ifr_data: 40 bytes.
type ifreq struct {
	name [16]byte
	data unsafe.Pointer
	_    [16]byte
}

// linkModeSpeeds are the speeds of the link-mode bits that name one, Mb/s.
var linkModeSpeeds = map[int]int{
	0: 10, 1: 10, 2: 100, 3: 100, 4: 1000, 5: 1000, 12: 10000, 15: 2500,
	17: 1000, 18: 10000, 19: 10000, 21: 20000, 22: 20000, 23: 40000, 24: 40000,
	25: 40000, 26: 40000, 31: 25000, 32: 25000, 33: 25000, 34: 50000, 35: 50000,
	36: 100000, 37: 100000, 38: 100000, 39: 100000, 40: 50000, 41: 1000,
	42: 10000, 43: 10000, 44: 10000, 45: 10000, 46: 10000, 47: 2500, 48: 5000,
}

// speedsOf turns link-mode bits into the speeds they name, slowest first.
func speedsOf(words []uint32) []int {
	seen := map[int]bool{}
	for bit, mbps := range linkModeSpeeds {
		if w := bit / 32; w < len(words) && words[w]&(1<<uint(bit%32)) != 0 {
			seen[mbps] = true
		}
	}
	var out []int
	for s := range seen {
		out = append(out, s)
	}
	sort.Ints(out)
	return out
}

func ethtool(fd int, name string, buf unsafe.Pointer) error {
	var r ifreq
	copy(r.name[:15], name)
	r.data = buf
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), siocETHTOOL, uintptr(unsafe.Pointer(&r))); e != 0 {
		return e
	}
	return nil
}

func ethtoolSpeeds(name string) ([]int, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	/* ethtool_link_settings: a 48-byte head, then three masks of
	 * link_mode_masks_nwords words each (supported, advertising, the
	 * partner's). Asked first with no words, the kernel says how many. */
	var buf [48 + 3*4*127]byte
	*(*uint32)(unsafe.Pointer(&buf[0])) = ethtoolGLINKSETTINGS
	if err := ethtool(fd, name, unsafe.Pointer(&buf[0])); err == nil {
		// link_mode_masks_nwords is the sixteenth byte.
		n := -int(int8(buf[15]))
		if n > 0 && n <= 127 {
			buf = [len(buf)]byte{}
			*(*uint32)(unsafe.Pointer(&buf[0])) = ethtoolGLINKSETTINGS
			buf[15] = byte(int8(n))
			if err := ethtool(fd, name, unsafe.Pointer(&buf[0])); err == nil {
				words := make([]uint32, n)
				for i := range words {
					words[i] = *(*uint32)(unsafe.Pointer(&buf[48+4*i]))
				}
				return speedsOf(words), nil
			}
		}
	}
	// ethtool_cmd: cmd, then the supported mask.
	var old [44]byte
	*(*uint32)(unsafe.Pointer(&old[0])) = ethtoolGSET
	if err := ethtool(fd, name, unsafe.Pointer(&old[0])); err != nil {
		return nil, err
	}
	return speedsOf([]uint32{*(*uint32)(unsafe.Pointer(&old[4]))}), nil
}
