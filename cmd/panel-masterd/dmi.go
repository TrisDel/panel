package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
)

/* The memory's kind, from the firmware's tables (1.148.0; decision 229).
 *
 * A PC says what memory it has in SMBIOS: one "memory device" (type 17)
 * per slot, with its kind (DDR4), speed and form (SODIMM). Linux shows the
 * tables in /sys/firmware/dmi/tables/DMI, readable by root alone, and the
 * System module runs as an account of its own -- so the master reads them
 * at start and passes the answer as -memory to a module that asks for it
 * (wants_memory). A board has no SMBIOS; its memory is known from its
 * model (linuxsysinfo.boardMemory). */

const dmiTables = "/sys/firmware/dmi/tables/DMI"

// firmwareMemory reads the tables; "" when there are none or they say nothing.
func firmwareMemory(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return dmiMemory(b)
}

var dmiMemoryKinds = map[byte]string{
	0x12: "DDR", 0x13: "DDR2", 0x18: "DDR3", 0x1A: "DDR4", 0x1B: "LPDDR",
	0x1C: "LPDDR2", 0x1D: "LPDDR3", 0x1E: "LPDDR4", 0x22: "DDR5", 0x23: "LPDDR5",
}

var dmiForms = map[byte]string{0x09: "DIMM", 0x0D: "SODIMM"}

/* dmiMemory says it as "DDR4-3200, 2 x 8 GB SODIMM": the kind and speed of
 * the first module, and each size; the modules' count when they are the
 * same size. */
func dmiMemory(t []byte) string {
	type module struct {
		kind, form string
		speed      int
		mb         uint64
	}
	var mods []module
	for len(t) >= 4 {
		typ, n := t[0], int(t[1])
		if n < 4 || n > len(t) {
			break
		}
		f := t[:n]
		// The strings follow, ended by two zero bytes.
		end := n
		for end+1 < len(t) && !(t[end] == 0 && t[end+1] == 0) {
			end++
		}
		next := end + 2
		if typ == 127 {
			break
		}
		if typ == 17 && n > 0x12 {
			size := binary.LittleEndian.Uint16(f[0x0C:])
			var mb uint64
			switch {
			case size == 0 || size == 0xFFFF:
			case size == 0x7FFF && n >= 0x20:
				mb = uint64(binary.LittleEndian.Uint32(f[0x1C:]) & 0x7FFFFFFF)
			case size&0x8000 != 0:
				mb = uint64(size&0x7FFF) / 1024
			default:
				mb = uint64(size)
			}
			if mb > 0 {
				m := module{kind: dmiMemoryKinds[f[0x12]], form: dmiForms[f[0x0E]], mb: mb}
				if n >= 0x22 {
					m.speed = int(binary.LittleEndian.Uint16(f[0x20:]))
				}
				if m.speed == 0 && n >= 0x17 {
					m.speed = int(binary.LittleEndian.Uint16(f[0x15:]))
				}
				mods = append(mods, m)
			}
		}
		if next > len(t) {
			break
		}
		t = t[next:]
	}
	if len(mods) == 0 || mods[0].kind == "" {
		return ""
	}
	out := mods[0].kind
	if mods[0].speed > 0 && mods[0].speed != 0xFFFF {
		out += fmt.Sprintf("-%d", mods[0].speed)
	}
	sizes := map[uint64]int{}
	for _, m := range mods {
		sizes[m.mb]++
	}
	var keys []uint64
	for k := range sizes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] > keys[j] })
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d × %s", sizes[k], gb(k)))
	}
	out += ", " + strings.Join(parts, " + ")
	if mods[0].form != "" {
		out += " " + mods[0].form
	}
	return out
}

func gb(mb uint64) string {
	if mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}
