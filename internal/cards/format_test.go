package cards

import "testing"

// The same outputs as web/app.js's formatters, case for case.
func TestTheFormattersMatchThePage(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{Pct(42), "42.0%"}, {Pct(0.06), "0.1%"},
		{Bytes(512), "512B"}, {Bytes(1536), "1.5K"}, {Bytes(20 * 1024 * 1024), "20M"},
		{Rate(0), "0b/s"}, {Rate(125), "1Kb/s"}, {Rate(6.9 * 1000 * 1000 / 8 * 8), "55Mb/s"},
		{Rate(1.25e6), "10Mb/s"},
		{Duration(51), "51s"}, {Duration(184), "3m 4s"}, {Duration(10080), "2h 48m"},
		{Duration(19*86400 + 4*3600), "19d 4h"},
		{Count(21258), "21,258"}, {Count(5), "5"}, {Count(1234567), "1,234,567"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestACardCarriesOnlyItsOwnShape(t *testing.T) {
	ok := Card{Type: TypeNumber, Level: LevelGood, Number: &Number{}}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
	for _, bad := range []Card{
		{Type: TypeNumber, Level: LevelGood},
		{Type: TypeNumber, Level: LevelGood, Number: &Number{}, List: &List{}},
		{Type: TypeGauge, Level: LevelGood, Number: &Number{}},
		{Type: TypeNumber, Level: "fine", Number: &Number{}},
		{Type: "pie", Level: LevelGood},
		{Type: TypeChart, Level: LevelGood, Chart: &Chart{Series: []string{"a", "b", "c"}}},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestADeclarationIsChecked(t *testing.T) {
	good := Decl{ID: "traffic", Type: TypeChart, Title: "Traffic", Every: 0.5, Ranges: []string{"24h"},
		History: "/api/net-history", Perm: "net.access"}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
	for _, bad := range []Decl{
		{ID: "Traffic", Type: TypeChart, Title: "T", Every: 1},
		{ID: "t1", Type: "pie", Title: "T", Every: 1},
		{ID: "t1", Type: TypeNumber, Title: "", Every: 1},
		{ID: "t1", Type: TypeNumber, Title: "T", Every: 0},
		{ID: "t1", Type: TypeNumber, Title: "T", Every: 1, Ranges: []string{"24h"}},
		{ID: "t1", Type: TypeChart, Title: "T", Every: 1, History: "https://elsewhere"},
		{ID: "t1", Type: TypeNumber, Title: "T", Every: 1, Link: "javascript:alert(1)"},
		{ID: "t1", Type: TypeNumber, Title: "T", Every: 1},
		{ID: "t1", Type: TypeNumber, Title: "T", Every: 1, Perm: "*"},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// A row's link is a page of the panel's, as a card's is (1.120.0).
func TestARowsLinkIsAPage(t *testing.T) {
	c := Card{Type: TypeList, Level: LevelGood, List: &List{Rows: []Row{{Name: "x", Link: "audit/12"}}}}
	if err := c.Validate(); err != nil {
		t.Errorf("audit/12: %v", err)
	}
	c.List.Rows[0].Link = "javascript:alert(1)"
	if err := c.Validate(); err == nil {
		t.Error("a script as a row's link")
	}
}
