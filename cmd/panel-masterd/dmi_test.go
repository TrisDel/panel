package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// memDevice is an SMBIOS type 17 structure of length 0x28, with no strings.
func memDevice(sizeMB uint16, ext uint32, form, kind byte, speed, configured uint16) []byte {
	f := make([]byte, 0x28)
	f[0], f[1] = 17, 0x28
	binary.LittleEndian.PutUint16(f[0x0C:], sizeMB)
	f[0x0E], f[0x12] = form, kind
	binary.LittleEndian.PutUint16(f[0x15:], speed)
	binary.LittleEndian.PutUint32(f[0x1C:], ext)
	binary.LittleEndian.PutUint16(f[0x20:], configured)
	return append(f, 0, 0)
}

/* What a PC's firmware says of its memory (1.148.0, decision 229): kind,
 * speed as configured, and each module. */
func TestTheFirmwareSaysWhatMemoryThereIs(t *testing.T) {
	other := append([]byte{4, 6, 0, 0, 1, 2}, 'C', 'P', 'U', 0, 0) // a processor, with a string
	end := []byte{127, 4, 0, 0, 0, 0}
	cat := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	for name, c := range map[string]struct {
		t    []byte
		want string
	}{
		"two the same": {cat(other, memDevice(8192, 0, 0x0D, 0x1A, 3200, 2933), memDevice(8192, 0, 0x0D, 0x1A, 3200, 2933), end),
			"DDR4-2933, 2 × 8 GB SODIMM"},
		"an empty slot": {cat(memDevice(0, 0, 0x09, 0x02, 0, 0), memDevice(16384, 0, 0x09, 0x22, 4800, 0), end),
			"DDR5-4800, 1 × 16 GB DIMM"},
		"large, in the extended size": {cat(memDevice(0x7FFF, 65536, 0x09, 0x1A, 2666, 2666), end),
			"DDR4-2666, 1 × 64 GB DIMM"},
		"different sizes": {cat(memDevice(4096, 0, 0x0D, 0x18, 1600, 0), memDevice(8192, 0, 0x0D, 0x18, 1600, 0), end),
			"DDR3-1600, 1 × 8 GB + 1 × 4 GB SODIMM"},
		"a kind not known": {cat(memDevice(4096, 0, 0x0D, 0x02, 0, 0), end), ""},
		"nothing":          {nil, ""},
		"cut short":        {[]byte{17, 0x28, 0}, ""},
	} {
		if got := dmiMemory(c.t); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	p := filepath.Join(t.TempDir(), "DMI")
	os.WriteFile(p, cat(memDevice(8192, 0, 0x0D, 0x1E, 4267, 0), end), 0o400)
	if got := firmwareMemory(p); got != "LPDDR4-4267, 1 × 8 GB SODIMM" {
		t.Errorf("from the file: %q", got)
	}
	if firmwareMemory(filepath.Join(t.TempDir(), "none")) != "" {
		t.Error("no tables, and an answer")
	}
}
