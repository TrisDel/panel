package api

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* New devices (1.199.0): each device found is new until sorted; given to
 * a person counts as sorted; a week unsorted, it is quieter; sorted one at
 * a time or many at once, by who may give devices away; Home says how
 * many wait. */
func TestNewDevicesWaitToBeSorted(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	reg := modreg.New(hub, log.New(io.Discard, "", 0))
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	api := New(Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	h := api.Handler()
	admin := &panelClient{t: t, h: h}
	admin.signIn("admin1", "admin pass 1")
	mom := &panelClient{t: t, h: h}
	mom.signIn("mom", "household pass 1")

	tv, phone, plug, old := "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:03", "aa:bb:cc:00:00:04"
	st.RecordDevicesSeen(ctx, []string{tv, phone, plug, old}, map[string]string{tv: "192.168.1.20"}, nil, map[string]string{tv: "samsung-tv"})
	// One seen first eight days ago: unsorted, quieter.
	if _, err := st.DB().ExecContext(ctx, `UPDATE net_device_seen SET first_ts = ? WHERE mac = ?`, time.Now().Add(-8*24*time.Hour).Unix(), old); err != nil {
		t.Fatal(err)
	}
	state := func() map[string]string {
		_, got := admin.do("GET", "/api/device-places", "")
		out := map[string]string{}
		for _, d := range got["devices"].([]any) {
			m := d.(map[string]any)
			out[m["mac"].(string)] = m["state"].(string) + "/" + str(m["place"])
		}
		return out
	}
	if s := state(); s[tv] != "new/" || s[old] != "unsorted/" {
		t.Errorf("found: %v", s)
	}
	c := api.newDevicesCard(ctx)
	if c.Level != cards.LevelWarn || c.Msg != "3 new devices to sort" || c.Note != "1 unsorted" || c.List.Rows[0].Name == "" {
		t.Errorf("Home: %+v", c)
	}

	// Given to a person: sorted as home's.
	anna, _ := st.AddPerson(ctx, "Anna", "green", "")
	st.SetDeviceOwner(ctx, phone, anna.ID)
	if s := state(); s[phone] != "sorted/home" {
		t.Errorf("a person's: %v", s)
	}
	// Sorted many at once, by who may; not by the household.
	if code, _ := mom.do("POST", "/api/device-place", `{"macs":["`+tv+`"],"place":"isolated"}`); code != 403 {
		t.Errorf("the household sorted: %d", code)
	}
	if _, got := admin.do("POST", "/api/device-place", `{"macs":["`+tv+`","`+plug+`"],"place":"isolated"}`); got["ok"] != true {
		t.Fatalf("sorted: %v", got)
	}
	if _, got := admin.do("POST", "/api/device-place", `{"macs":["`+old+`"],"place":"somewhere"}`); got["ok"] != false {
		t.Errorf("an unknown place: %v", got)
	}
	if s := state(); s[tv] != "sorted/isolated" || s[plug] != "sorted/isolated" || s[old] != "unsorted/" {
		t.Errorf("after sorting: %v", s)
	}
	c = api.newDevicesCard(ctx)
	if c.Level != cards.LevelGood || c.List.Empty == "" {
		t.Errorf("Home after: %+v", c)
	}
	// "" makes it new again.
	admin.do("POST", "/api/device-place", `{"macs":["`+tv+`"],"place":""}`)
	if s := state(); s[tv] != "new/" {
		t.Errorf("new again: %v", s)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
