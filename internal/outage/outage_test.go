package outage

import (
	"testing"
	"time"
)

var t0 = time.Unix(1791480000, 0)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// rounds makes a round every ten seconds from t0: 'u' up, 'd' down with the modem answering, 'x' down and the modem not.
func rounds(from time.Time, s string) []Round {
	var out []Round
	for i, c := range s {
		r := Round{At: from.Add(time.Duration(i) * 10 * time.Second), Internet: c == 'u', Gateway: yes()}
		if c == 'x' {
			r.Gateway = no()
		}
		out = append(out, r)
	}
	return out
}

/* A minute or more down is an outage, from the first round that found it
 * down to the first that found it back; less is not; the modem answering
 * says the provider's side; the same rounds offered again are not counted
 * twice. */
func TestAMinuteDownIsAnOutage(t *testing.T) {
	var tr Tracker
	got := tr.Feed(rounds(t0, "uudddddduu")) // down from 20 s, back at 80 s: a minute
	if len(got) != 1 || !got[0].Start.Equal(t0.Add(20*time.Second)) || got[0].Length() != time.Minute ||
		got[0].Rounds != 6 || got[0].Cut || got[0].Cause() != "your modem answered; the line beyond it did not" {
		t.Fatalf("a minute down: %+v", got)
	}
	if again := tr.Feed(rounds(t0, "uudddddduu")); len(again) != 0 {
		t.Errorf("the same rounds counted again: %+v", again)
	}
	var short Tracker
	if got := short.Feed(rounds(t0, "udddddu")); len(got) != 0 { // 50 s
		t.Errorf("under a minute logged: %+v", got)
	}
	var modem Tracker
	if got := modem.Feed(rounds(t0, "uxxxxxxxu")); len(got) != 1 || got[0].Cause() != "your modem did not answer either" {
		t.Errorf("the modem down too: %+v", got)
	}
}

/* Fed a minute at a time, as panel-api reads them: one outage across the
 * readings, said as going on while it does. */
func TestAnOutageAcrossReadings(t *testing.T) {
	var tr Tracker
	all := rounds(t0, "uuddddddddddddu") // down 20 s to 140 s
	if got := tr.Feed(all[:6]); len(got) != 0 || tr.Ongoing(t0.Add(55*time.Second)) != nil {
		t.Fatalf("too early: %+v %+v", got, tr.Ongoing(t0.Add(55*time.Second)))
	}
	if got := tr.Feed(all[:12]); len(got) != 0 {
		t.Fatalf("not over yet: %+v", got)
	}
	if o := tr.Ongoing(t0.Add(115 * time.Second)); o == nil || !o.Start.Equal(t0.Add(20*time.Second)) {
		t.Errorf("not said as going on: %+v", o)
	}
	got := tr.Feed(all)
	if len(got) != 1 || got[0].Length() != 2*time.Minute || tr.Ongoing(t0.Add(150*time.Second)) != nil {
		t.Errorf("across readings: %+v", got)
	}
}

/* A gap in the watching ends an outage at the last round that saw it,
 * marked cut; nothing is said of the time not watched; and an outage not
 * seen for a minute before the gap is not one. */
func TestAGapInTheWatchingCutsIt(t *testing.T) {
	var tr Tracker
	tr.Feed(rounds(t0, "udddddddd")) // down from 10 s, last seen down at 80 s
	got := tr.Feed(rounds(t0.Add(10*time.Minute), "uu"))
	if len(got) != 1 || !got[0].Cut || got[0].Length() != 70*time.Second {
		t.Errorf("cut by a gap: %+v", got)
	}
	if tr.Ongoing(t0.Add(10*time.Minute)) != nil {
		t.Error("still going on after the gap")
	}
	var brief Tracker
	brief.Feed(rounds(t0, "uddd"))
	if got := brief.Feed(rounds(t0.Add(10*time.Minute), "uu")); len(got) != 0 {
		t.Errorf("thirty seconds before a gap logged: %+v", got)
	}
	// Watching stopped while down: not said as going on.
	var stopped Tracker
	stopped.Feed(rounds(t0, "udddddddd"))
	if stopped.Ongoing(t0.Add(5*time.Minute)) != nil {
		t.Error("going on, though nothing has been seen for minutes")
	}
}
