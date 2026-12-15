package homecards

import "panel/internal/cards"

/* DNS is the dns module's card. The hit rate leads because it is why
 * clients are pointed at this machine; the counts beside it are what the
 * rate is a rate of.
 *
 * problem is the module's own sentence when it cannot read dnsmasq's
 * figures ("dnsmasq is not running"). Shown as the card's note rather than
 * in the status line: a resolver whose figures cannot be read is not
 * necessarily a resolver that is failing. */
func DNS(queries int, hitRate float64, cacheSize int, problem string) cards.Card {
	c := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood}
	n := &cards.Number{Unit: "%", Decimals: 1, HighGood: true}
	c.Number = n
	if problem != "" {
		n.Caption = "figures unavailable"
		c.Pill = &cards.Pill{Text: "not reporting"}
		n.Figures = []cards.Figure{{Label: "Queries", Value: "-"}, {Label: "Cache size", Value: "-"}}
		return c
	}
	c.Pill = &cards.Pill{Text: "Answering", Good: true}
	if queries == 0 {
		// Not 0%: a resolver nobody has asked has no hit rate, and zero
		// reads as a broken cache.
		n.Caption = "nothing asked yet"
	} else {
		n.Value = cards.F(hitRate)
		n.Bar = cards.F(hitRate)
		n.Caption = "answered from cache"
	}
	n.Figures = []cards.Figure{
		{Label: "Queries", Value: cards.Count(int64(queries))},
		/* The size dnsmasq was given, not how full it is -- dnsmasq does
		 * not say that. "Cached entries" until 1.123.0, read by the
		 * operator as a count. */
		{Label: "Cache size", Value: cards.Count(int64(cacheSize))},
	}
	return c
}
