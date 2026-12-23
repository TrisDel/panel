package store

import (
	"context"
	"testing"
	"time"
)

func TestAFarEndIsNamedForEveryDevice(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Unix(1791480000, 0)
	if err := s.SetFarName(ctx, "addr:185.199.108.10", " Work VPN ", "", "robin", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFarName(ctx, "name:vpn.example.com", "Work VPN", "", "robin", now); err != nil {
		t.Fatal(err)
	}
	got, err := s.FarNames(ctx)
	if err != nil || len(got) != 2 || got["addr:185.199.108.10"].Name != "Work VPN" || got["addr:185.199.108.10"].SetBy != "robin" {
		t.Fatalf("%+v %v", got, err)
	}
	// Named again: replaced; emptied: gone.
	s.SetFarName(ctx, "addr:185.199.108.10", "Office", "", "anna", now.Add(time.Hour))
	if got, _ := s.FarNames(ctx); got["addr:185.199.108.10"].Name != "Office" || got["addr:185.199.108.10"].SetBy != "anna" {
		t.Errorf("renamed: %+v", got)
	}
	s.SetFarName(ctx, "addr:185.199.108.10", "", "", "anna", now)
	if got, _ := s.FarNames(ctx); len(got) != 1 {
		t.Errorf("taken away: %+v", got)
	}
	for _, bad := range [][2]string{{"185.199.108.10", "x"}, {"addr:", "x"}, {"addr:1.2.3.4", "a name much longer than forty characters in all"},
		{"addr:1.2.3.4", "two\nlines"}, {"place:rustoria.uk", "x"}} {
		if err := s.SetFarName(ctx, bad[0], bad[1], "", "", now); err == nil {
			t.Errorf("%q %q accepted", bad[0], bad[1])
		}
	}
}

// A whole site, and what it is (1.230.0).
func TestAWholeSiteIsNamedAsAKind(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	now := time.Unix(1791480000, 0)
	if err := s.SetFarName(ctx, "site:rustoria.uk", "Rustoria", "games", "robin", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.FarNames(ctx); got["site:rustoria.uk"].Kind != "games" || got["site:rustoria.uk"].Name != "Rustoria" {
		t.Errorf("%+v", got)
	}
	if err := s.SetFarName(ctx, "site:rustoria.uk", "Rustoria", "weather", "robin", now); err == nil {
		t.Error("a kind there isn't")
	}
}
