/* Package outage finds the internet's outages in the line's rounds
 * (1.190.0; design/appliances.md, decision 378).
 *
 * A round is the net module's echo of the gateway and the two public
 * addresses, every ten seconds (internal/netprobe). The internet is down in
 * a round when neither public address answered. An outage is the internet
 * down for MinDown or more: from the first round that found it down to the
 * first that found it back. Whether the gateway -- normally the modem --
 * answered meanwhile says on which side of it the trouble was.
 *
 * Only what was watched is said. Rounds further apart than MaxGap are a gap
 * in the watching -- the panel restarted, the machine was off -- and an
 * outage running into one ends at the last round that saw it, marked Cut,
 * rather than being stretched across time nobody saw. */
package outage

import "time"

// MinDown is how long the internet must be down to be an outage (decision 378: a minute).
const MinDown = time.Minute

// MaxGap is how far apart rounds may be and still be one watching.
const MaxGap = 45 * time.Second

// Round is one round of the line: whether the internet answered, and the gateway (nil: not asked).
type Round struct {
	At       time.Time `json:"at"`
	Internet bool      `json:"internet"`
	Gateway  *bool     `json:"gateway,omitempty"`
}

// Outage is one stretch of the internet down.
type Outage struct {
	Start time.Time
	// End is the first round that found it back; for one Cut, the last that found it down.
	End time.Time
	// Rounds are the rounds that found it down; GatewayAsked of them asked the gateway, GatewayUp were answered.
	Rounds, GatewayAsked, GatewayUp int
	// Cut: the watching stopped before the internet came back.
	Cut bool
}

// Length is how long it was down, as far as it was seen.
func (o Outage) Length() time.Duration { return o.End.Sub(o.Start) }

/* Cause says on which side of the gateway the trouble was, as a person
 * reads it; "" when the gateway was not asked. The gateway answering in
 * most of the rounds is the provider's side. */
func (o Outage) Cause() string {
	switch {
	case o.GatewayAsked == 0:
		return ""
	case o.GatewayUp*2 >= o.GatewayAsked:
		return "your modem answered; the line beyond it did not"
	default:
		return "your modem did not answer either"
	}
}

// Tracker follows the rounds as they come.
type Tracker struct {
	last time.Time
	down *Outage
}

// Last is the newest round taken, zero before any.
func (t *Tracker) Last() time.Time { return t.last }

/* Feed takes rounds, oldest first; any at or before the newest already
 * taken are skipped, so the same rounds may be offered again. It returns
 * the outages that ended. */
func (t *Tracker) Feed(rounds []Round) []Outage {
	var ended []Outage
	closeAt := func(o Outage) {
		if o.Length() >= MinDown {
			ended = append(ended, o)
		}
	}
	for _, r := range rounds {
		if !t.last.IsZero() && !r.At.After(t.last) {
			continue
		}
		if t.down != nil && r.At.Sub(t.last) > MaxGap {
			o := *t.down
			o.Cut = true
			closeAt(o)
			t.down = nil
		}
		if !r.Internet {
			if t.down == nil {
				t.down = &Outage{Start: r.At}
			}
			t.down.End = r.At
			t.down.Rounds++
			if r.Gateway != nil {
				t.down.GatewayAsked++
				if *r.Gateway {
					t.down.GatewayUp++
				}
			}
		} else if t.down != nil {
			o := *t.down
			o.End = r.At
			closeAt(o)
			t.down = nil
		}
		t.last = r.At
	}
	return ended
}

/* Ongoing is the outage going on as of now, if the internet has been down
 * for MinDown already and the watching has not stopped; End is now. */
func (t *Tracker) Ongoing(now time.Time) *Outage {
	if t.down == nil || now.Sub(t.last) > MaxGap {
		return nil
	}
	o := *t.down
	o.End = now
	if o.Length() < MinDown {
		return nil
	}
	return &o
}
