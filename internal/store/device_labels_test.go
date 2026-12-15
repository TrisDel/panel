package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestADeviceIsNamedAndTheNameTakenAway(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Unix(1792641600, 0)
	if err := st.SetDeviceLabel(ctx, "AA:BB:CC:00:00:01", " Anna's iPhone ", "phone", "admin1", now); err != nil {
		t.Fatal(err)
	}
	l, _ := st.DeviceLabels(ctx)
	if got := l["aa:bb:cc:00:00:01"]; got.Name != "Anna's iPhone" || got.Kind != "phone" || got.SetBy != "admin1" {
		t.Errorf("kept: %+v", l)
	}
	// Only a kind: a plug the panel could not name.
	st.SetDeviceLabel(ctx, "aa:bb:cc:00:00:02", "", "plug", "admin1", now)
	for _, bad := range [][3]string{{"aa:bb", "x", ""}, {"aa:bb:cc:00:00:03", strings.Repeat("x", 41), ""},
		{"aa:bb:cc:00:00:03", "a\nb", ""}, {"aa:bb:cc:00:00:03", "x", "spaceship"}} {
		if err := st.SetDeviceLabel(ctx, bad[0], bad[1], bad[2], "a", now); err == nil {
			t.Errorf("taken: %q", bad)
		}
	}
	st.SetDeviceLabel(ctx, "aa:bb:cc:00:00:01", "", "", "admin1", now)
	if l, _ := st.DeviceLabels(ctx); len(l) != 1 || l["aa:bb:cc:00:00:02"].Kind != "plug" {
		t.Errorf("after taking one away: %+v", l)
	}
	if KindWords("plug") != "Smart plug" || KindWords("x") != "" {
		t.Error("kind words")
	}
}
