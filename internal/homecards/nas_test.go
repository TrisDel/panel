package homecards

import (
	"strings"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/nas"
)

func TestTheDisksCardSaysTheWorstFirst(t *testing.T) {
	ok := NASDisk{Name: "disk1", Mounted: true, Mirror: true, Bytes: 100, Free: 50}
	if c := Disks([]NASDisk{ok}); c.Level != cards.LevelGood || c.Status.Text != "1 disk, all well" || c.Status.Detail != "1 mirrored" {
		t.Errorf("all well: %+v %+v", c, c.Status)
	}
	full := NASDisk{Name: "stick", Mounted: true, Bytes: 100, Free: 5}
	gone := ok
	gone.Missing = 1
	c := Disks([]NASDisk{full, gone})
	if c.Level != cards.LevelBad || !strings.Contains(c.Msg, "a disk of the mirror disk1 is missing") {
		t.Errorf("a missing disk is not said first: %+v", c)
	}
	errs := ok
	errs.Errors = 3
	if c := Disks([]NASDisk{errs}); c.Level != cards.LevelWarn || !strings.Contains(c.Msg, "disks have had 3 read or write errors") {
		t.Errorf("errors: %+v", c)
	}
	dmg := ok
	dmg.Damaged = 1
	if c := Disks([]NASDisk{dmg}); c.Level != cards.LevelBad || !strings.Contains(c.Msg, "1 damaged copy") {
		t.Errorf("damage: %+v", c)
	}
	busy := ok
	busy.Op = "balance"
	if c := Disks([]NASDisk{busy}); c.Level != cards.LevelGood || !strings.Contains(c.Status.Detail, "copying onto both") {
		t.Errorf("copying: %+v", c.Status)
	}
	if c := Disks(nil); c.Status.Text != "No disk is in use yet" {
		t.Errorf("none: %+v", c.Status)
	}
	if err := Disks([]NASDisk{gone}).Validate(); err != nil {
		t.Errorf("the card's shape: %v", err)
	}
}

// The figures Home's Storage and Disks tiles read (1.167.0): the disks mounted, added up.
func TestTheDisksCardCarriesItsFigures(t *testing.T) {
	c := Disks([]NASDisk{{Name: "a", Mounted: true, Mirror: true, Bytes: 100, Free: 60},
		{Name: "b", Mounted: true, Bytes: 50, Free: 10}, {Name: "c", Bytes: 1000, Free: 1000}})
	f := c.Facts
	if f["free"] != 70 || f["bytes"] != 150 || f["disks"] != 3 || f["mirrors"] != 1 {
		t.Errorf("facts: %v", f)
	}
	if c := Disks(nil); c.Facts["disks"] != 0 || c.Facts == nil {
		t.Errorf("none: %v", c.Facts)
	}
	if c := Disks([]NASDisk{{Name: "a", Mounted: true, Mirror: true, Bytes: 100, Free: 60}, {Name: "b", Mounted: true, Mirror: true, Bytes: 9, Free: 8}}); c.Status.Detail != "2 mirrored" {
		t.Errorf("mirrors: %+v", c.Status)
	}
}

/* Who is using the shares (1.167.0, decision 288): a row a person on a
 * machine, its shares and since when; how many shares and people. */
func TestTheSharesCardSaysWhoIsUsingThem(t *testing.T) {
	at := time.Date(2026, 10, 9, 7, 30, 0, 0, time.UTC)
	c := Shares(4, []nas.Session{{User: "anna", Machine: "192.168.1.5", Shares: []string{"Films", "Photos"}, Since: at},
		{User: "anna", Machine: "192.168.1.9", Shares: []string{}}, {User: "ben", Machine: "192.168.1.6", Shares: []string{"Music"}, Since: at}})
	if c.Facts["shares"] != 4 || c.Facts["people"] != 2 || c.Level != cards.LevelGood {
		t.Errorf("facts: %v", c.Facts)
	}
	r := c.List.Rows
	if len(r) != 3 || r[0].Name != "anna" || r[0].Detail != "on 192.168.1.5 \u00b7 Films, Photos" || r[0].When != "2026-10-09T07:30:00Z" ||
		r[1].Detail != "on 192.168.1.9, nothing open" || r[1].When != "" || r[2].Name != "ben" {
		t.Errorf("rows: %+v", r)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("the card's shape: %v", err)
	}
	if c := Shares(2, nil); c.List.Empty != "Nobody is using the shares now" || c.Facts["people"] != 0 || len(c.List.Rows) != 0 || c.List.Rows == nil {
		t.Errorf("nobody: %+v", c.List)
	}
	if c := Shares(0, nil); c.List.Empty != "No folder is shared yet" {
		t.Errorf("no shares: %+v", c.List)
	}
}

// A row a disk, for the Fleet page's look (1.185.0): what is wrong, else what it is and how much is free.
func TestTheDisksCardHasARowADisk(t *testing.T) {
	const G = int64(1) << 30
	c := Disks([]NASDisk{
		{Name: "films", Mounted: true, Mirror: true, Bytes: 2048 * G, Free: 1229 * G},
		{Name: "stick", Mounted: true, Bytes: 64 * G, Free: 5 * G},
		{Name: "old", Mounted: false},
		{Name: "pair", Mounted: true, Mirror: true, Missing: 1},
		{Name: "check", Mounted: true, Damaged: 2},
		{Name: "worn", Mounted: true, Errors: 1, Bytes: 10 * G, Free: 5 * G},
	})
	want := []string{"films|Mirrored · 1.2T free of 2T|", "stick|One disk · 5G free of 64G|warn", "old|not plugged in|bad",
		"pair|a disk of the mirror is missing|bad", "check|2 damaged copies the check could not repair|bad", "worn|1 read or write error|warn"}
	if len(c.Status.Rows) != len(want) {
		t.Fatalf("rows: %+v", c.Status.Rows)
	}
	for i, r := range c.Status.Rows {
		if got := r.Name + "|" + r.Detail + "|" + r.Level; got != want[i] {
			t.Errorf("%s, not %s", got, want[i])
		}
	}
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
	if r := Disks([]NASDisk{{Name: "c", Mounted: true, Damaged: 1}}).Status.Rows[0]; r.Detail != "1 damaged copy the check could not repair" {
		t.Errorf("one copy: %s", r.Detail)
	}
	// A tenth free is not nearly full; less is.
	if r := Disks([]NASDisk{{Name: "t", Mounted: true, Bytes: 50, Free: 5}}).Status.Rows[0]; r.Level != "" {
		t.Errorf("a tenth free: %+v", r)
	}
	if r := Disks([]NASDisk{{Name: "t", Mounted: true, Bytes: 51, Free: 5}}).Status.Rows[0]; r.Level != cards.LevelWarn {
		t.Errorf("less than a tenth free: %+v", r)
	}
	if r := Disks([]NASDisk{{Name: "e", Mounted: true, Errors: 3, Bytes: 10, Free: 5}}).Status.Rows[0]; r.Detail != "3 read or write errors" {
		t.Errorf("errors: %s", r.Detail)
	}
	// At most twelve.
	var many []NASDisk
	for i := 0; i < 13; i++ {
		many = append(many, NASDisk{Name: "d", Mounted: true, Bytes: 10, Free: 5})
	}
	if c := Disks(many); len(c.Status.Rows) != 12 || c.Validate() != nil {
		t.Errorf("thirteen: %d", len(c.Status.Rows))
	}
	if c := Disks(nil); len(c.Status.Rows) != 0 {
		t.Errorf("none: %v", c.Status.Rows)
	}
}

// Sizes as the pages write them.
func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0B", 512: "512B", 1023: "1023B", 1024: "1K", 1536: "1.5K", 10 * 1024: "10K",
		10239: "10K", 1 << 20: "1M", 47 << 10: "47K", 1288490188800: "1.2T", 5 << 50: "5120T", 5: "5B", 10854: "11K", 9830: "9.6K"} {
		if got := Size(n); got != want {
			t.Errorf("%d: %s, not %s", n, got, want)
		}
	}
}
