// Package cards is what a Home card is (1.99.0; design/appliances.md,
// decisions 36-40): a declaration in a module's manifest, and content in
// one of five shapes that Home -- and, from 4c, another device's Home and
// the mobile app -- draws without any code of the module's.
//
// A module answers GET /cards?ids=a,b with {"cards": {"a": Card, ...}}.
// The core has cards of its own (the clients on the network, the busiest
// devices, the recent changes), declared here rather than in a manifest,
// because the data they join is the core's.
package cards

import (
	"fmt"
	"regexp"
	"strings"
)

// The five types (decision 37).
const (
	TypeNumber = "number"
	TypeGauge  = "gauge"
	TypeList   = "list"
	TypeChart  = "chart"
	TypeStatus = "status"
)

// Levels, which the status line at the top of Home sums up.
const (
	LevelGood = "good"
	LevelWarn = "warn"
	LevelBad  = "bad"
	// LevelOff is a card switched off on purpose (its module disabled): no
	// problem, and not silent either (1.96.1).
	LevelOff = "off"
)

// Decl is a card as its manifest declares it.
type Decl struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
	// Link is the page the card opens ("m/net"), or none: a card with
	// controls in it (the traffic chart) is not also a link.
	Link string `json:"link,omitempty"`
	// Default puts the card on Home for an account that has not edited it.
	Default bool `json:"default,omitempty"`
	// Every is the card's pace in seconds while a Home is open (decision 40,
	// A): the traffic chart twice a second, a disk figure once a minute.
	Every float64 `json:"every"`
	// Wide cards take a row of their own; the others share one.
	Wide bool `json:"wide,omitempty"`
	// When names a module that must be on for this card to be offered:
	// the router's cards when Router is off have nothing to say.
	When string `json:"when,omitempty"`
	/* App names an application of the module's that must be installed
	 * for this card to be offered (1.109.0): Now playing needs Jellyfin. */
	App string `json:"app,omitempty"`
	// Option is the one choice a card may take (decision 30).
	Option *Option `json:"option,omitempty"`
	// Ranges are the spans a chart can show beyond its live window, read
	// from History when chosen.
	Ranges  []string `json:"ranges,omitempty"`
	History string   `json:"history,omitempty"`
	// Perm is the permission a viewer needs to see the card: the one its
	// module's own page needs. A card goes only to accounts that hold it.
	Perm string `json:"perm"`
	/* Private keeps the card to this panel: a paired one is not shown it
	 * (1.102.1, the operator's choice) -- the cards that say which
	 * devices on the network are doing what. */
	Private bool `json:"private,omitempty"`
}

// Option is a card's one choice: its name, what the picker says, and the
// value it has until somebody chooses (e.g. "" for "the uplink").
type Option struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Default string `json:"default,omitempty"`
}

var idRE = regexp.MustCompile(`^[a-z][a-z0-9_]{1,23}$`)
var linkRE = regexp.MustCompile(`^[a-z][a-z0-9/_-]{0,40}$`)
var historyRE = regexp.MustCompile(`^/api/[a-z0-9/_-]{1,60}$`)

// Validate checks a declaration before anything of it is trusted.
func (d Decl) Validate() error {
	if !idRE.MatchString(d.ID) {
		return fmt.Errorf("card id %q must match %s", d.ID, idRE)
	}
	switch d.Type {
	case TypeNumber, TypeGauge, TypeList, TypeChart, TypeStatus:
	default:
		return fmt.Errorf("card %s: type %q is not one of number, gauge, list, chart, status", d.ID, d.Type)
	}
	if d.Title == "" || len(d.Title) > 40 {
		return fmt.Errorf("card %s: a title of 1 to 40 characters is required", d.ID)
	}
	if d.Link != "" && !linkRE.MatchString(d.Link) {
		return fmt.Errorf("card %s: link %q is not a page", d.ID, d.Link)
	}
	if d.Every < 0.25 || d.Every > 3600 {
		return fmt.Errorf("card %s: every must be between 0.25 and 3600 seconds", d.ID)
	}
	if d.When != "" && !regexp.MustCompile(`^[a-z][a-z0-9_]{1,15}$`).MatchString(d.When) {
		return fmt.Errorf("card %s: when %q is not a module", d.ID, d.When)
	}
	if d.App != "" && !regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`).MatchString(d.App) {
		return fmt.Errorf("card %s: app %q is not an app's id", d.ID, d.App)
	}
	if d.Option != nil && (!idRE.MatchString(d.Option.Name) || d.Option.Label == "") {
		return fmt.Errorf("card %s: an option needs a name and a label", d.ID)
	}
	if len(d.Ranges) > 0 && d.Type != TypeChart {
		return fmt.Errorf("card %s: only a chart has ranges", d.ID)
	}
	if d.History != "" && !historyRE.MatchString(d.History) {
		return fmt.Errorf("card %s: history %q is not a panel endpoint", d.ID, d.History)
	}
	if !permRE.MatchString(d.Perm) {
		return fmt.Errorf("card %s: perm %q is not a permission", d.ID, d.Perm)
	}
	return nil
}

var permRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// Card is one card's content, in its type's shape. Exactly one of the
// type fields is set, the one Type names.
type Card struct {
	Type string `json:"type"`
	// Level and Msg are what the status line reads: Msg says what is wrong
	// when Level is bad or warn ("a disk is nearly full").
	Level string `json:"level"`
	Msg   string `json:"msg,omitempty"`
	// Note is the short line at the right of the card's heading
	// ("12 known", "under 1%"), and Pill a tag beside the title.
	Note string `json:"note,omitempty"`
	Pill *Pill  `json:"pill,omitempty"`
	// Facts are figures other parts of Home read without drawing them:
	// the status line's "online for 19 days" is the Status card's uptime.
	Facts map[string]float64 `json:"facts,omitempty"`

	Number *Number `json:"number,omitempty"`
	Gauge  *Gauge  `json:"gauge,omitempty"`
	List   *List   `json:"list,omitempty"`
	Chart  *Chart  `json:"chart,omitempty"`
	Status *Status `json:"status,omitempty"`
}

// Pill is a tag: "Answering", "Up", "3h uptime".
type Pill struct {
	Text string `json:"text"`
	Good bool   `json:"good,omitempty"`
}

// Figure is one of the small labelled figures under a number or a gauge.
type Figure struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Number is a figure with a caption, and optionally a bar, a sparkline
// and small figures. Value is nil when there is nothing to show ("–").
type Number struct {
	Value    *float64 `json:"value"`
	Decimals int      `json:"decimals,omitempty"`
	// Unit follows the figure ("%", " of 3"); Format "count" adds digit
	// grouping.
	Unit    string `json:"unit,omitempty"`
	Format  string `json:"format,omitempty"`
	Caption string `json:"caption,omitempty"`
	// Bar is a share of 0-100; Hot marks it a warning; HighGood says the
	// top of the bar is the good end (a cache hit rate).
	Bar      *float64  `json:"bar,omitempty"`
	Hot      bool      `json:"hot,omitempty"`
	HighGood bool      `json:"high_good,omitempty"`
	Spark    []float64 `json:"spark,omitempty"`
	Figures  []Figure  `json:"figures,omitempty"`
}

// Gauge is one meter drawn as a ring, or up to four drawn as bars.
type Gauge struct {
	Ring    *Ring    `json:"ring,omitempty"`
	Bars    []Bar    `json:"bars,omitempty"`
	Figures []Figure `json:"figures,omitempty"`
}

// Ring is a share of a whole, with the figure in its middle and a key.
type Ring struct {
	Pct    float64 `json:"pct"`
	Center string  `json:"center"`
	Label  string  `json:"label"`
	Keys   []Key   `json:"keys,omitempty"`
}

// Key is one line of a ring's key: its swatch ("on", "off", "none").
type Key struct {
	Swatch string `json:"swatch"`
	Label  string `json:"label"`
	Value  string `json:"value"`
}

// Bar is one meter of several.
type Bar struct {
	Label string  `json:"label"`
	Pct   float64 `json:"pct"`
	Text  string  `json:"text"`
	Hot   bool    `json:"hot,omitempty"`
}

// List is rows of a name, a detail and up to three columns.
type List struct {
	Columns []string `json:"columns,omitempty"`
	Rows    []Row    `json:"rows"`
	// Empty is what the list says when it has no rows, which is not
	// always "nothing" ("per-device accounting is not running").
	Empty string `json:"empty,omitempty"`
	/* Figures are a line of short figures under the rows, "0% lost · 2 ms
	 * · 41 °C" (1.145.2: the Health card, compact when all is well). */
	Figures []string `json:"figures,omitempty"`
	/* More is every row, for "Show all", which opens them in a drawer
	 * rather than going to the card's page (1.145.2). */
	More []Row `json:"more,omitempty"`
}

// Row is one row: Hint is the name's hover (where a guess came from).
type Row struct {
	Name   string `json:"name"`
	Hint   string `json:"hint,omitempty"`
	Detail string `json:"detail,omitempty"`
	When   string `json:"when,omitempty"` // RFC3339, drawn as "3 minutes ago"
	Cols   []Col  `json:"cols,omitempty"`
	// Level marks a row that is a warning or a problem (1.100.0: the
	// Activity card's "Cable out on eth0"); empty is ordinary.
	Level string `json:"level,omitempty"`
	/* Key names a row across updates, so a row with buttons keeps them
	 * while somebody presses one (1.108.0). Required with Actions. */
	Key string `json:"key,omitempty"`
	// Actions are the row's buttons: Media's pause and stop.
	Actions []Action `json:"actions,omitempty"`
	/* Link is the page the row opens (1.120.0: the Activity card's lines,
	 * each to what it is about). A card with linked rows is not itself a
	 * link: it says "Show all" instead. */
	Link string `json:"link,omitempty"`
}

/* Action is a button on a row (1.108.0; design/appliances.md, "Containers
 * and Media"): Home POSTs Args to Post under the card's own module's API
 * -- /api/m/<module><post> -- where the module checks Perm, as it would
 * for its own page. Home shows the button only to an account holding
 * Perm, and never on another panel's card: across panels, requests are
 * proposals, never actions. */
type Action struct {
	Label string            `json:"label"`
	Post  string            `json:"post"`
	Args  map[string]string `json:"args,omitempty"`
	Perm  string            `json:"perm"`
}

var postRE = regexp.MustCompile(`^/[a-z][a-z0-9/_-]{0,39}$`)
var argRE = regexp.MustCompile(`^[a-z][a-z_]{0,19}$`)
var rowKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func (a Action) validate() error {
	if a.Label == "" || len(a.Label) > 20 {
		return fmt.Errorf("an action needs a label of 1 to 20 characters")
	}
	if !postRE.MatchString(a.Post) || strings.Contains(a.Post, "//") {
		return fmt.Errorf("action %q: %q is not a path of the module's", a.Label, a.Post)
	}
	if !permRE.MatchString(a.Perm) {
		return fmt.Errorf("action %q: perm %q is not a permission", a.Label, a.Perm)
	}
	if len(a.Args) > 4 {
		return fmt.Errorf("action %q: at most four arguments", a.Label)
	}
	for k, v := range a.Args {
		if !argRE.MatchString(k) || len(v) > 128 {
			return fmt.Errorf("action %q: argument %q", a.Label, k)
		}
	}
	return nil
}

// Col is one column's text; Class carries the chart's colours ("down",
// "up") and Idle quiets a figure that is nothing.
type Col struct {
	Text  string `json:"text"`
	Class string `json:"class,omitempty"`
	Idle  bool   `json:"idle,omitempty"`
}

// Chart is one sample of one or two series, appended to what the page
// holds: the page keeps the window, the stream carries the newest point.
// Series are per choice of the card's option (per interface), so every
// viewer's choice is in the one broadcast.
type Chart struct {
	Unit   string               `json:"unit"` // "bps"
	Series []string             `json:"series"`
	At     float64              `json:"at"` // Unix seconds, fractional
	Values map[string][]float64 `json:"values"`
	// Default is the option value "" stands for (the uplink's name), and
	// Choices what the picker offers.
	Default string   `json:"default,omitempty"`
	Choices []string `json:"choices,omitempty"`
}

// Status is a sentence with a level (and the card's Level is its level).
type Status struct {
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"`
	/* Rows are what the line sums, one each -- a disk, an app -- for the
	 * Fleet page's look at a panel (1.185.0, decision 374). Home does not
	 * draw them. Name, Detail and Level only. */
	Rows []Row `json:"rows,omitempty"`
}

// maxStatusRows is how many rows a status card carries.
const maxStatusRows = 12

// Validate checks that a card has the one shape its type names. The web
// tier checks what a module sends before passing it on.
func (c Card) Validate() error {
	switch c.Level {
	case LevelGood, LevelWarn, LevelBad, LevelOff:
	default:
		return fmt.Errorf("level %q is not good, warn, bad or off", c.Level)
	}
	set := 0
	for _, b := range []bool{c.Number != nil, c.Gauge != nil, c.List != nil, c.Chart != nil, c.Status != nil} {
		if b {
			set++
		}
	}
	want := map[string]bool{
		TypeNumber: c.Number != nil, TypeGauge: c.Gauge != nil, TypeList: c.List != nil,
		TypeChart: c.Chart != nil, TypeStatus: c.Status != nil,
	}
	ok, known := want[c.Type]
	if !known {
		return fmt.Errorf("type %q is not a card type", c.Type)
	}
	if set != 1 || !ok {
		return fmt.Errorf("a %s card carries exactly its own shape", c.Type)
	}
	if c.Gauge != nil && len(c.Gauge.Bars) > 4 {
		return fmt.Errorf("a gauge has at most four bars")
	}
	if c.Number != nil && len(c.Number.Figures) > 3 {
		return fmt.Errorf("a number has at most three small figures")
	}
	if c.Chart != nil && (len(c.Chart.Series) == 0 || len(c.Chart.Series) > 2) {
		return fmt.Errorf("a chart has one or two series")
	}
	if c.Status != nil {
		if len(c.Status.Rows) > maxStatusRows {
			return fmt.Errorf("a status card has at most %d rows", maxStatusRows)
		}
		for _, r := range c.Status.Rows {
			switch r.Level {
			case "", LevelGood, LevelWarn, LevelBad:
			default:
				return fmt.Errorf("a row's level %q is not good, warn or bad", r.Level)
			}
			if r.Name == "" || len(r.Actions) > 0 || r.Link != "" || len(r.Cols) > 0 {
				return fmt.Errorf("a status card's row is a name and a line")
			}
		}
	}
	if c.List != nil {
		if len(c.List.Figures) > 4 {
			return fmt.Errorf("a list has at most four figures")
		}
		for _, f := range c.List.Figures {
			if f == "" || len(f) > 40 {
				return fmt.Errorf("a list's figure is 1 to 40 characters")
			}
		}
		for _, r := range append(append([]Row{}, c.List.Rows...), c.List.More...) {
			if len(r.Cols) > 3 {
				return fmt.Errorf("a list row has at most three columns")
			}
			switch r.Level {
			case "", LevelGood, LevelWarn, LevelBad:
			default:
				return fmt.Errorf("a row's level %q is not good, warn or bad", r.Level)
			}
			if len(r.Actions) > 3 {
				return fmt.Errorf("a row has at most three actions")
			}
			if r.Link != "" && !linkRE.MatchString(r.Link) {
				return fmt.Errorf("a row's link %q is not a page", r.Link)
			}
			if len(r.Actions) > 0 && !rowKeyRE.MatchString(r.Key) {
				return fmt.Errorf("a row with actions needs a key")
			}
			for _, a := range r.Actions {
				if err := a.validate(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Reply is what GET /cards answers.
type Reply struct {
	Cards map[string]Card `json:"cards"`
}

// F makes a *float64, for the optional figures.
func F(v float64) *float64 { return &v }
