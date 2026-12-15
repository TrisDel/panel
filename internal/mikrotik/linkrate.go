package mikrotik

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

/* A device's link, read from what the AP says of it (1.221.0; the
 * operator, 2 December 2026: "I want to see those connection details per
 * device in the panel. So tx and rx rate, channel width connected and
 * which channel").
 *
 * RouterOS's registration table gives the rate each way ("516.2Mbps",
 * "1000.0kbps"; older versions "286.7Mbps-20MHz/2S/SGI") and the mode
 * ("5ghz-ax"), not the width or streams. Those are worked back from the
 * rate: every Wi-Fi rate is its subcarriers × bits per symbol × coding ×
 * streams ÷ symbol time, so a rate names its width and streams -- unless
 * two match (Wi-Fi 6 at 20 MHz with 2 streams is exactly 40 MHz with 1),
 * when nothing is said rather than a guess. His wAP's own figures: 516.2
 * is Wi-Fi 6, 40 MHz, 2 streams; 400.0 Wi-Fi 5, 40 MHz, 2 streams. */

// Link is a device's link one way: the rate, and what it says of the connection.
type Link struct {
	Kbit int64 `json:"kbit"`
	// Width in MHz and Streams, 0 when the rate does not say for sure.
	Width   int `json:"width_mhz,omitempty"`
	Streams int `json:"streams,omitempty"`
}

var rateRE = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([kMG]?)bps`)
var explicitRE = regexp.MustCompile(`-([0-9]+)MHz/([0-9]+)S`)

// RateKbit reads RouterOS's "516.2Mbps", "1000.0kbps" as kbit/s; 0 when it says none.
func RateKbit(s string) int64 {
	m := rateRE.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	switch m[2] {
	case "k":
	case "M":
		v *= 1000
	case "G":
		v *= 1_000_000
	default:
		v /= 1000
	}
	return int64(math.Round(v))
}

// Generation is the Wi-Fi a mode ("5ghz-ax") says: "6", "5", "4", or "" for the older ones.
func Generation(mode string) string {
	switch {
	case strings.HasSuffix(mode, "-be"):
		return "7"
	case strings.HasSuffix(mode, "-ax"):
		return "6"
	case strings.HasSuffix(mode, "-ac"):
		return "5"
	case strings.HasSuffix(mode, "-n"):
		return "4"
	}
	return ""
}

// maxStreams is the most streams a link is taken to have (LinkOf).
const maxStreams = 2

// bitsPerCarrier is, by MCS, bits per symbol × coding rate (up to 1024-QAM 5/6).
var bitsPerCarrier = []float64{0.5, 1, 1.5, 2, 3, 4, 4.5, 5, 6, 20.0 / 3, 7.5, 25.0 / 3}

/* LinkOf is one way of a device's link: its rate, and its width and
 * streams when the rate says them. Rates repeat across widths (Wi-Fi 6 at
 * 40 MHz with 2 streams is 20 MHz with 4), so what can be is narrowed:
 * at most the radio's width now (maxWidth, 0 when not known) and at most
 * maxStreams streams -- 2, the home APs' (wAP ax, cAP ax: 2×2) and the
 * phones' and laptops'. A rate that still fits two ways says neither. */
func LinkOf(rate, mode string, maxWidth int) Link {
	l := Link{Kbit: RateKbit(rate)}
	if m := explicitRE.FindStringSubmatch(rate); m != nil {
		l.Width, _ = strconv.Atoi(m[1])
		l.Streams, _ = strconv.Atoi(m[2])
		return l
	}
	if l.Kbit == 0 {
		return l
	}
	widths := []int{20, 40, 80, 160}
	if strings.HasPrefix(mode, "2ghz") {
		widths = []int{20, 40}
	}
	type fit struct{ w, n int }
	var fits []fit
	add := func(w, n int) {
		for _, f := range fits {
			if f.w == w && f.n == n {
				return
			}
		}
		fits = append(fits, fit{w, n})
	}
	try := func(carriers map[int]float64, symbols []float64, mcs int) {
		for _, w := range widths {
			c, ok := carriers[w]
			if !ok || maxWidth > 0 && w > maxWidth {
				continue
			}
			for n := 1; n <= maxStreams; n++ {
				for m := 0; m < mcs; m++ {
					for _, t := range symbols {
						kbit := c * bitsPerCarrier[m] * float64(n) / t * 1000
						if math.Abs(kbit-float64(l.Kbit)) <= math.Max(150, float64(l.Kbit)*0.005) {
							add(w, n)
						}
					}
				}
			}
		}
	}
	switch Generation(mode) {
	case "6", "7":
		try(map[int]float64{20: 234, 40: 468, 80: 980, 160: 1960}, []float64{13.6, 14.4, 16}, 12)
	case "5":
		try(map[int]float64{20: 52, 40: 108, 80: 234, 160: 468}, []float64{4, 3.6}, 10)
	case "4":
		try(map[int]float64{20: 52, 40: 108}, []float64{4, 3.6}, 8)
	}
	if len(fits) == 1 {
		l.Width, l.Streams = fits[0].w, fits[0].n
	}
	return l
}
