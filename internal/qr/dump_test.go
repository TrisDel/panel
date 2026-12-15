package qr

import (
	"encoding/json"
	"os"
	"testing"
)

// Not a check: writes matrices for comparing with another encoder (QR_DUMP=path).
func TestDump(t *testing.T) {
	path := os.Getenv("QR_DUMP")
	if path == "" {
		t.Skip()
	}
	var out []map[string]any
	for _, text := range dumpTexts() {
		for m := -1; m < 8; m++ {
			c, err := encode([]byte(text), m)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, map[string]any{"text": text, "mask": m, "chosen": c.Mask, "version": c.Version, "rows": c.Rows()})
		}
	}
	b, _ := json.Marshal(out)
	os.WriteFile(path, b, 0o644)
}

func dumpTexts() []string {
	long := ""
	for i := 0; len(long) < 300; i++ {
		long += "WIFI:T:WPA;S:Huis van Robin " + string(rune('a'+i%26)) + ";P:wachtwoord;;"
	}
	v32 := ""
	for len(v32) < 1460 {
		v32 += "0123456789abcdefghijklmnopqrstuvwxyz"
	}
	auto := []string{}
	for i := 0; i < 40; i++ {
		t := ""
		for j := 0; j <= (i*37)%170; j++ {
			t += string(rune('A' + (i*7+j*13)%26))
		}
		auto = append(auto, "WIFI:T:WPA;S:"+t+";P:"+t[:min(len(t), 20)]+"pass;;")
	}
	return append([]string{"a", "WIFI:T:WPA;S:Thuis;P:correct horse;;", "Hé ☕ €", "WIFI:T:WPA;S:" + string(make([]byte, 0)) + "x;P:12345678;;",
		long[:60], long[:120], long[:200], long[:260], long[:300], v32[:1460]}, auto...)
}
