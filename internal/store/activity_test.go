package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMomentsAreKeptSevenDaysAndOfferedOnce(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now()
	add := func(m Moment) bool {
		t.Helper()
		ok, err := st.AddMoment(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	add(Moment{TS: now.Add(-8 * 24 * time.Hour), Source: "net", Kind: "link", Text: "old"})
	add(Moment{TS: now.Add(-time.Minute), Source: "net", Kind: "link", Level: "bad", Text: "eth0: cable out"})
	if !add(Moment{TS: now, Source: "broker", Kind: "change", Text: "kept", Dedupe: "e1:1"}) {
		t.Error("a new moment was not recorded")
	}
	if add(Moment{TS: now, Source: "broker", Kind: "change", Text: "kept", Dedupe: "e1:1"}) {
		t.Error("the same moment was recorded twice")
	}
	if n, err := st.PruneMoments(ctx, now); err != nil || n != 1 {
		t.Errorf("pruned %d: %v", n, err)
	}
	got, err := st.ListMoments(ctx, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Text != "kept" || got[1].Level != "bad" {
		t.Errorf("%+v", got)
	}
}

func TestRecordDevicesSeenSaysWhichAreNew(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	added, empty, err := st.RecordDevicesSeen(ctx, []string{"AA:00:00:00:00:01", "aa:00:00:00:00:02"}, nil, nil, nil)
	if err != nil || len(added) != 2 || !empty {
		t.Fatalf("first sweep: %v %v %v", added, empty, err)
	}
	added, empty, err = st.RecordDevicesSeen(ctx, []string{"aa:00:00:00:00:01", "aa:00:00:00:00:03", "AA:00:00:00:00:03"}, nil, nil, nil)
	if err != nil || len(added) != 1 || added[0] != "aa:00:00:00:00:03" || empty {
		t.Errorf("second sweep: %v %v %v", added, empty, err)
	}
}
