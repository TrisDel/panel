package store

import (
	"context"
	"testing"
	"time"
)

func TestRecordDevicesSeenInsertsAndReads(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	got, err := st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected nothing recorded yet, got %d", len(got))
	}

	macs := []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}
	addrs := map[string]string{
		"aa:bb:cc:dd:ee:01": "192.168.50.10",
		"aa:bb:cc:dd:ee:02": "192.168.50.11",
	}
	ifaces := map[string]string{
		"aa:bb:cc:dd:ee:01": "eth1",
		"aa:bb:cc:dd:ee:02": "eth1",
	}
	if _, _, err := st.RecordDevicesSeen(ctx, macs, addrs, ifaces, nil); err != nil {
		t.Fatal(err)
	}

	got, err = st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(got))
	}
	for _, d := range got {
		if d.FirstSeen.IsZero() || d.LastSeen.IsZero() {
			t.Fatalf("expected both timestamps set: %+v", d)
		}
		if d.LastIface != "eth1" {
			t.Fatalf("expected the interface recorded: %+v", d)
		}
	}
}

func TestRecordDevicesSeenPreservesFirstSeen(t *testing.T) {
	// The whole reason first_ts is a separate column: seeing a device again
	// must not reset when it was first seen, or "new on this network" can
	// never be answered.
	st, _ := testStore(t)
	ctx := context.Background()

	mac := "aa:bb:cc:dd:ee:01"
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Backdate the first sighting so a second one has something to
	// overwrite if the SQL is wrong.
	if _, err := st.db.ExecContext(ctx,
		`UPDATE net_device_seen SET first_ts = ?, last_ts = ? WHERE mac = ?`,
		time.Now().Add(-48*time.Hour).Unix(), time.Now().Add(-48*time.Hour).Unix(), mac); err != nil {
		t.Fatal(err)
	}

	before, err := st.DeviceSeenByMAC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	firstBefore := before[mac].FirstSeen

	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	after, err := st.DeviceSeenByMAC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !after[mac].FirstSeen.Equal(firstBefore) {
		t.Fatalf("first_seen must not move on a repeat sighting: was %v, now %v",
			firstBefore, after[mac].FirstSeen)
	}
	if !after[mac].LastSeen.After(firstBefore) {
		t.Fatalf("last_seen should have advanced: first=%v last=%v",
			after[mac].FirstSeen, after[mac].LastSeen)
	}
}

func TestRecordDevicesSeenKeepsPreviousAddressWhenSweepHasNone(t *testing.T) {
	// A device can be present in the neighbour table with no usable
	// address for that sweep. Blanking the last known address in that case
	// would lose the only thing that lets an absent device be shown as
	// more than a bare MAC.
	st, _ := testStore(t)
	ctx := context.Background()

	mac := "aa:bb:cc:dd:ee:01"
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac},
		map[string]string{mac: "192.168.50.10"},
		map[string]string{mac: "eth1"}, nil); err != nil {
		t.Fatal(err)
	}

	// Second sweep: same device, no address detail.
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	byMAC, err := st.DeviceSeenByMAC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byMAC[mac].LastAddr != "192.168.50.10" {
		t.Fatalf("expected the previous address kept, got %q", byMAC[mac].LastAddr)
	}
	if byMAC[mac].LastIface != "eth1" {
		t.Fatalf("expected the previous interface kept, got %q", byMAC[mac].LastIface)
	}
}

func TestRecordDevicesSeenUpdatesAddressWhenItChanges(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	mac := "aa:bb:cc:dd:ee:01"
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac},
		map[string]string{mac: "192.168.50.10"},
		map[string]string{mac: "eth1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac},
		map[string]string{mac: "192.168.50.133"},
		map[string]string{mac: "eth1"}, nil); err != nil {
		t.Fatal(err)
	}

	byMAC, err := st.DeviceSeenByMAC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byMAC[mac].LastAddr != "192.168.50.133" {
		t.Fatalf("expected the new address recorded, got %q", byMAC[mac].LastAddr)
	}
}

func TestRecordDevicesSeenLowercasesAndSkipsBlanks(t *testing.T) {
	// The neighbour table's casing is not guaranteed to match anything
	// else's -- the same trap the lease join hit at 0.90.0.
	st, _ := testStore(t)
	ctx := context.Background()

	if _, _, err := st.RecordDevicesSeen(ctx,
		[]string{"AA:BB:CC:DD:EE:01", "", "  "}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	got, err := st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected blanks skipped and one device recorded, got %d: %+v", len(got), got)
	}
	if got[0].MAC != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("expected the MAC lowercased for joining, got %q", got[0].MAC)
	}
}

func TestRecordDevicesSeenEmptyBatchIsANoop(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	if _, _, err := st.RecordDevicesSeen(ctx, nil, nil, nil, nil); err != nil {
		t.Fatalf("an empty sweep is not an error: %v", err)
	}
}

func TestDevicesSeenOrdersByRecency(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	if _, _, err := st.RecordDevicesSeen(ctx,
		[]string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Push one into the past so the ordering has something to sort on.
	if _, err := st.db.ExecContext(ctx,
		`UPDATE net_device_seen SET last_ts = ? WHERE mac = 'aa:bb:cc:dd:ee:01'`,
		time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	got, err := st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].MAC != "aa:bb:cc:dd:ee:02" {
		t.Fatalf("expected most-recently-seen first, got %+v", got)
	}
}

func TestADeviceKeepsItsNameWhenSeenWithoutOne(t *testing.T) {
	/* The neighbour table reports a device whether or not DHCP ever gave
	 * it a name. Overwriting on every sighting would erase the name the
	 * moment the device was seen by ARP alone -- so a device would be
	 * named for a few seconds after a lease and anonymous thereafter,
	 * which is worse than never having had one.
	 */
	st, _ := testStore(t)
	ctx := context.Background()
	const mac = "aa:bb:cc:dd:ee:10"

	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac},
		map[string]string{mac: "192.168.50.20"},
		map[string]string{mac: "eth1"},
		map[string]string{mac: "laptop"}); err != nil {
		t.Fatal(err)
	}

	// Seen again, by ARP, with no name.
	if _, _, err := st.RecordDevicesSeen(ctx, []string{mac},
		map[string]string{mac: "192.168.50.20"},
		map[string]string{mac: "eth1"}, nil); err != nil {
		t.Fatal(err)
	}

	got, err := st.DevicesSeen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, d := range got {
		if d.MAC != mac {
			continue
		}
		found = true
		if d.Name != "laptop" {
			t.Errorf("the name is %q after a nameless sighting, want laptop", d.Name)
		}
	}
	if !found {
		t.Fatal("the device was not recorded")
	}
}
