package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"panel/internal/homecards"
)

/* The Clients card from the record's counts is the card from reading the
 * whole record (1.189.0): devices recorded and online, recorded and gone
 * for a fortnight, joined this hour, seen this week, and online but not yet
 * recorded -- with the week's and the hour's edges where a second is cut. */
func TestTheClientsCardFromCountsIsTheSame(t *testing.T) {
	p := mkTestPanel(t)
	ctx := context.Background()
	macs := []string{"aa:00:00:00:00:01", "aa:00:00:00:00:02", "aa:00:00:00:00:03", "aa:00:00:00:00:04", "aa:00:00:00:00:05"}
	if _, _, err := p.st.RecordDevicesSeen(ctx, macs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second).Add(400 * time.Millisecond) // a fraction, as a real clock has
	set := func(mac string, first, last time.Time) {
		if _, err := p.st.DB().ExecContext(ctx, `UPDATE net_device_seen SET first_ts = ?, last_ts = ? WHERE mac = ?`,
			first.Unix(), last.Unix(), mac); err != nil {
			t.Fatal(err)
		}
	}
	week, hour := 7*24*time.Hour, time.Hour
	set(macs[0], now.Add(-30*24*time.Hour), now.Add(-14*24*time.Hour))            // gone a fortnight
	set(macs[1], now.Add(-30*24*time.Hour), now.Add(-14*24*time.Hour))            // gone a fortnight, online now
	set(macs[2], now.Add(-hour).Truncate(time.Second), now)                       // the hour's edge: before it
	set(macs[3], now.Add(-hour).Truncate(time.Second).Add(time.Second), now)      // just inside the hour
	set(macs[4], now.Add(-30*24*time.Hour), now.Add(-week).Truncate(time.Second)) // the week's edge: before it
	present := []homecards.Client{{MAC: "AA:00:00:00:00:02"}, {MAC: "aa:00:00:00:00:04"}, {MAC: "bb:00:00:00:00:09"}}

	devs, err := p.st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var seen []homecards.Seen
	for _, d := range devs {
		seen = append(seen, homecards.Seen{MAC: d.MAC, FirstSeen: d.FirstSeen, LastSeen: d.LastSeen})
	}
	whole := homecards.Clients(present, seen, now)

	asked := []string{}
	for _, c := range present {
		asked = append(asked, c.MAC)
	}
	r, w, j, last, err := p.st.DevicesSeenCounts(ctx, asked, now.Add(-week), now.Add(-hour))
	if err != nil {
		t.Fatal(err)
	}
	counted := homecards.ClientsCounted(present, homecards.SeenCounts{Recorded: r, Week: w, Joined: j, LastOf: last}, now)
	a, _ := json.Marshal(whole)
	b, _ := json.Marshal(counted)
	if string(a) != string(b) {
		t.Errorf("\nread whole: %s\n   counted: %s", a, b)
	}
	if r != 5 || j != 1 || len(last) != 2 {
		t.Errorf("counts: %d recorded, %d joined, %d of those online found; want 5, 1, 2", r, j, len(last))
	}
}
