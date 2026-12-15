package cards

import (
	"strings"
	"testing"
)

func TestARowsActionsAreChecked(t *testing.T) {
	ok := Action{Label: "Pause", Post: "/command", Args: map[string]string{"session": "s1", "command": "pause"}, Perm: "media.control"}
	card := func(key string, as ...Action) Card {
		return Card{Type: TypeList, Level: LevelGood, List: &List{Rows: []Row{{Name: "Heat", Key: key, Actions: as}}}}
	}
	if err := card("s1", ok).Validate(); err != nil {
		t.Errorf("a good action: %v", err)
	}
	for name, c := range map[string]Card{
		"no key":            card("", ok),
		"four":              card("s1", ok, ok, ok, ok),
		"a full url":        card("s1", Action{Label: "x", Post: "https://evil.example/x", Perm: "media.control"}),
		"out of the module": card("s1", Action{Label: "x", Post: "/../../api/users", Perm: "media.control"}),
		"no perm":           card("s1", Action{Label: "x", Post: "/command"}),
		"no label":          card("s1", Action{Post: "/command", Perm: "media.control"}),
		"odd argument":      card("s1", Action{Label: "x", Post: "/command", Perm: "media.control", Args: map[string]string{"X-Header": "1"}}),
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A list's figures and its rows for Show all (1.145.2) are checked as its rows are.
func TestAListsFiguresAndMore(t *testing.T) {
	ok := Card{Type: TypeList, Level: LevelGood, List: &List{Rows: []Row{}, Figures: []string{"0% lost", "2 ms"},
		More: []Row{{Name: "DNS", Link: "household", Level: LevelWarn}}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]*List{
		"five figures":    {Figures: []string{"a", "b", "c", "d", "e"}},
		"an empty figure": {Figures: []string{""}},
		"a long figure":   {Figures: []string{strings.Repeat("x", 41)}},
		"a level in More": {More: []Row{{Name: "x", Level: "loud"}}},
		"a link in More":  {More: []Row{{Name: "x", Link: "http://elsewhere"}}},
	} {
		if err := (Card{Type: TypeList, Level: LevelGood, List: l}).Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A status card's rows (1.185.0): a name and a line each, at most twelve.
func TestAStatusCardsRows(t *testing.T) {
	c := func(rows ...Row) Card {
		return Card{Type: TypeStatus, Level: LevelGood, Status: &Status{Text: "x", Rows: rows}}
	}
	if err := c(Row{Name: "disk1", Detail: "well"}, Row{Name: "disk2", Level: LevelWarn}, Row{Name: "d3", Level: LevelBad}, Row{Name: "d4", Level: LevelGood}).Validate(); err != nil {
		t.Errorf("good rows: %v", err)
	}
	twelve := make([]Row, 12)
	for i := range twelve {
		twelve[i] = Row{Name: "r"}
	}
	if err := c(twelve...).Validate(); err != nil {
		t.Errorf("twelve: %v", err)
	}
	for what, card := range map[string]Card{
		"thirteen":  c(append(twelve, Row{Name: "r"})...),
		"a level":   c(Row{Name: "r", Level: "loud"}),
		"no name":   c(Row{Detail: "x"}),
		"an action": c(Row{Name: "r", Key: "k", Actions: []Action{{Label: "Go", Post: "/x", Perm: "p"}}}),
		"a link":    c(Row{Name: "r", Link: "m/nas"}),
		"columns":   c(Row{Name: "r", Cols: []Col{{Text: "a"}}}),
	} {
		if card.Validate() == nil {
			t.Errorf("%s taken", what)
		}
	}
}
