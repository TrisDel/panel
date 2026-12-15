package store

import (
	"context"
	"testing"
)

// Speed tests (1.220.0): kept newest first, the last 100, by device too; out-of-range speeds refused.
func TestSpeedTestsAreKeptNewestFirstAndOnlyTheLast100(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	for i := 0; i < 105; i++ {
		mac := "aa:bb:cc:dd:ee:01"
		if i%2 == 1 {
			mac = "AA:BB:CC:DD:EE:02"
		}
		if _, err := st.AddSpeedTest(ctx, SpeedTest{MAC: mac, Device: "iPhone", Via: "Living room", Band: "5", Signal: -55,
			DownKbit: int64(1000 + i), UpKbit: 500, PingMS: 3, App: true}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.SpeedTests(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != SpeedTestsKept || all[0].DownKbit != 1104 || all[99].DownKbit != 1005 || !all[0].App || all[0].Via != "Living room" {
		t.Fatalf("%d kept, first %+v, last %+v", len(all), all[0], all[len(all)-1])
	}
	mine, _ := st.SpeedTests(ctx, "aa:bb:cc:dd:ee:02")
	if len(mine) != 50 || mine[0].MAC != "aa:bb:cc:dd:ee:02" {
		t.Errorf("one device's: %d, %+v", len(mine), mine[0])
	}
	if _, err := st.AddSpeedTest(ctx, SpeedTest{DownKbit: MaxSpeedKbit + 1}); err == nil {
		t.Error("11 Gbit/s taken")
	}
	if _, err := st.AddSpeedTest(ctx, SpeedTest{DownKbit: -1}); err == nil {
		t.Error("a negative speed taken")
	}
}
