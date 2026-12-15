package linuxsysinfo

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBox is a /sys and /proc laid out as a Raspberry Pi 4's, with a USB SSD and a USB Ethernet adapter.
func fakeBox(t *testing.T) *Sampler {
	t.Helper()
	root := t.TempDir()
	sys, proc := filepath.Join(root, "sys"), filepath.Join(root, "proc")
	w := func(path, body string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, at string) {
		os.MkdirAll(filepath.Dir(at), 0o755)
		os.MkdirAll(target, 0o755)
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
	}
	dev := filepath.Join(sys, "devices")
	// The SD card, with the system on its second partition.
	sd := filepath.Join(dev, "platform", "emmc2", "mmc_host", "mmc0", "mmc0:0001", "block", "mmcblk0")
	w(filepath.Join(sd, "size"), "62521344\n")
	w(filepath.Join(sd, "queue", "rotational"), "0\n")
	w(filepath.Join(sd, "device", "type"), "SD\n")
	w(filepath.Join(sd, "device", "name"), "SN32G\n")
	w(filepath.Join(sd, "mmcblk0p2", "partition"), "2\n")
	link(sd, filepath.Join(sys, "block", "mmcblk0"))
	link(filepath.Join(sd, "mmcblk0p2"), filepath.Join(sys, "class", "block", "mmcblk0p2"))
	// Its boot area, not a disk of its own.
	boot := filepath.Join(dev, "platform", "emmc2", "mmcblk0boot0")
	w(filepath.Join(boot, "size"), "8192\n")
	link(boot, filepath.Join(sys, "block", "mmcblk0boot0"))
	// A USB SSD on a USB 3 port.
	usb := filepath.Join(dev, "platform", "scb", "usb2", "2-1")
	w(filepath.Join(usb, "speed"), "5000\n")
	sda := filepath.Join(usb, "2-1:1.0", "host0", "target0:0:0", "0:0:0:0", "block", "sda")
	w(filepath.Join(sda, "size"), "976773168\n")
	w(filepath.Join(sda, "queue", "rotational"), "1\n") // what a USB bridge says, stick or SSD
	w(filepath.Join(sda, "device", "vendor"), "Samsung \n")
	w(filepath.Join(sda, "device", "model"), "Portable SSD T5\n")
	link(sda, filepath.Join(sys, "block", "sda"))
	// A loop device, and an empty card reader: neither is a disk.
	w(filepath.Join(sys, "block", "loop0", "size"), "100\n")
	reader := filepath.Join(dev, "platform", "reader", "block", "sdb")
	w(filepath.Join(reader, "size"), "0\n")
	link(reader, filepath.Join(sys, "block", "sdb"))
	// The Pi's own port, up at a gigabit; a USB adapter, down; a bridge.
	eth0 := filepath.Join(dev, "platform", "scb", "genet", "net", "eth0")
	w(filepath.Join(eth0, "operstate"), "up\n")
	w(filepath.Join(eth0, "speed"), "1000\n")
	os.MkdirAll(filepath.Join(eth0, "device"), 0o755)
	os.Symlink("../../../../bus/platform/drivers/bcmgenet", filepath.Join(eth0, "device", "driver"))
	link(eth0, filepath.Join(sys, "class", "net", "eth0"))
	eth1 := filepath.Join(usb, "2-1:1.1", "net", "eth1")
	w(filepath.Join(eth1, "operstate"), "down\n")
	w(filepath.Join(eth1, "speed"), "1000\n") // some drivers keep the last speed while down
	os.MkdirAll(filepath.Join(eth1, "device"), 0o755)
	os.Symlink("../../../bus/usb/drivers/r8152", filepath.Join(eth1, "device", "driver"))
	link(eth1, filepath.Join(sys, "class", "net", "eth1"))
	wlan := filepath.Join(dev, "platform", "mmc1", "net", "wlan0")
	w(filepath.Join(wlan, "operstate"), "up\n")
	os.MkdirAll(filepath.Join(wlan, "device"), 0o755)
	os.MkdirAll(filepath.Join(wlan, "wireless"), 0o755)
	os.Symlink("../../../bus/sdio/drivers/brcmfmac", filepath.Join(wlan, "device", "driver"))
	link(wlan, filepath.Join(sys, "class", "net", "wlan0"))
	br := filepath.Join(dev, "virtual", "net", "br0")
	w(filepath.Join(br, "operstate"), "up\n")
	link(br, filepath.Join(sys, "class", "net", "br0"))

	w(filepath.Join(proc, "self", "mounts"), "/dev/mmcblk0p2 / ext4 rw 0 0\n/dev/mmcblk0p1 /boot/firmware vfat rw 0 0\n")
	w(filepath.Join(proc, "device-tree", "model"), "Raspberry Pi 4 Model B Rev 1.5\x00")
	w(filepath.Join(proc, "meminfo"), "MemTotal:        3884324 kB\nMemFree:          100000 kB\nMemAvailable:    2000000 kB\nBuffers: 0 kB\nCached: 0 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	return &Sampler{procRoot: proc, sysRoot: sys}
}

/* What is in the box (1.148.0): the memory and its kind from the board's
 * model, each disk and what it is, the system's first, and each port that
 * is hardware, with the speeds it supports. */
func TestTheMachineSaysWhatIsInTheBox(t *testing.T) {
	was := LinkModes
	t.Cleanup(func() { LinkModes = was })
	LinkModes = func(name string) ([]int, error) {
		if name == "eth0" {
			return []int{10, 100, 1000}, nil
		}
		return nil, errors.New("not supported")
	}
	hw := fakeBox(t).Hardware("")
	if hw.Memory == nil || hw.Memory.TotalBytes != 3884324*1024 || hw.Memory.Kind != "LPDDR4-3200" {
		t.Errorf("memory %+v", hw.Memory)
	}
	var disks []string
	for _, d := range hw.Storage {
		disks = append(disks, strings.Join([]string{d.Name, d.Kind, d.Model, d.Link,
			map[bool]string{true: "system"}[d.System]}, "|"))
	}
	want := "mmcblk0|SD card|SN32G||system\nsda|USB drive|Samsung Portable SSD T5|USB 3, 5 Gb/s|"
	if strings.Join(disks, "\n") != want {
		t.Errorf("storage\n%s\nwant\n%s", strings.Join(disks, "\n"), want)
	}
	if len(hw.Storage) == 2 && hw.Storage[0].SizeBytes != 62521344*512 {
		t.Errorf("the card's size %d", hw.Storage[0].SizeBytes)
	}
	var ports []string
	for _, p := range hw.Ports {
		ports = append(ports, strings.Join([]string{p.Name, p.Kind, p.Driver, p.Bus,
			map[bool]string{true: "up", false: "down"}[p.Up]}, "|"))
	}
	if strings.Join(ports, "\n") != "eth0|Ethernet|bcmgenet||up\neth1|Ethernet|r8152|USB|down\nwlan0|Wi-Fi|brcmfmac||up" {
		t.Errorf("ports\n%s", strings.Join(ports, "\n"))
	}
	if hw.Ports[0].SpeedMbps != 1000 || len(hw.Ports[0].Supported) != 3 || hw.Ports[1].SpeedMbps != 0 {
		t.Errorf("eth0 %+v, eth1 %+v", hw.Ports[0], hw.Ports[1])
	}
	// What the firmware said wins over the board's model.
	s := fakeBox(t)
	if got := s.Hardware("DDR4-3200, 2 × 8 GB SODIMM").Memory.Kind; got != "DDR4-3200, 2 × 8 GB SODIMM" {
		t.Errorf("the firmware's: %q", got)
	}
}

func TestABoardsMemoryIsKnownFromItsModel(t *testing.T) {
	for model, want := range map[string]string{
		"Raspberry Pi 4 Model B Rev 1.5": "LPDDR4-3200", "Raspberry Pi 5 Model B Rev 1.0": "LPDDR4X-4267",
		"Raspberry Pi 3 Model B Plus Rev 1.3": "LPDDR2", "FriendlyElec NanoPi R5S": "LPDDR4X",
		"Some Board": "", "": "",
	} {
		if got := boardMemory(model); got != want {
			t.Errorf("%q: %q, want %q", model, got, want)
		}
	}
}

func TestTheSpeedsALinkModeMaskNames(t *testing.T) {
	// 10/100/1000 full and half, autoneg (6, no speed), and 2.5G (bit 47).
	words := []uint32{1<<0 | 1<<1 | 1<<2 | 1<<3 | 1<<4 | 1<<5 | 1<<6, 1 << (47 - 32)}
	got := speedsOf(words)
	if len(got) != 4 || got[0] != 10 || got[3] != 2500 {
		t.Errorf("%v", got)
	}
	if len(speedsOf(nil)) != 0 {
		t.Error("no words, and speeds")
	}
}
