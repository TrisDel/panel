package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"panel/internal/devid"
)

// Who asked for an address since a moment (1.197.0): newest first, the older left out.
func TestDevicesThatAskedSince(t *testing.T) {
	dir := t.TempDir()
	write := func(mac string, when int64, host string) {
		os.WriteFile(filepath.Join(dir, devid.SeenFile(mac)), []byte("options=1,3,6\nhostname="+host+"\nseen="+itoa64(when)+"\n"), 0o644)
	}
	write("aa:bb:cc:00:00:01", 1000, "old")
	write("aa:bb:cc:00:00:02", 2000, "ESP_3A2B1C")
	write("aa:bb:cc:00:00:03", 3000, "newer")
	os.WriteFile(filepath.Join(dir, "not-a-mac"), []byte("seen=5000\n"), 0o644)
	ident := &devid.Identifier{OUIDir: t.TempDir(), SeenDir: dir}
	got := askedSince(ident, time.Unix(2000, 0))
	if len(got) != 2 || got[0].MAC != "aa:bb:cc:00:00:03" || got[1].MAC != "aa:bb:cc:00:00:02" || got[1].Hostname != "ESP_3A2B1C" {
		t.Errorf("%+v", got)
	}
	if len(askedSince(nil, time.Unix(0, 0))) != 0 {
		t.Error("no identifier")
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
