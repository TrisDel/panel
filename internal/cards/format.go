package cards

import (
	"fmt"
	"math"
	"strconv"
)

/* The page's formatters, for the figures a card carries as text. Kept the
 * same as web/app.js's pct, bytes, rate and duration, because a figure
 * that reads one way on the card and another on the page it opens is two
 * answers to one question. format_test.go holds them to the same outputs. */

// Pct is "42.0%".
func Pct(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) + "%" }

// Bytes is 1024-based: "512B", "1.5K", "20M".
func Bytes(n float64) string {
	u := []string{"B", "K", "M", "G", "T"}
	i := 0
	for math.Abs(n) >= 1024 && i < len(u)-1 {
		n /= 1024
		i++
	}
	return shown(n, i) + u[i]
}

// Rate is bits per second, 1000-based: "55Mb/s" from bytes per second.
func Rate(bytesPerSecond float64) string {
	n := bytesPerSecond * 8
	u := []string{"b", "Kb", "Mb", "Gb", "Tb"}
	i := 0
	for math.Abs(n) >= 1000 && i < len(u)-1 {
		n /= 1000
		i++
	}
	return shown(n, i) + u[i] + "/s"
}

func shown(n float64, i int) string {
	if i == 0 {
		return strconv.FormatFloat(math.Round(n), 'f', -1, 64)
	}
	if math.Abs(n) < 10 {
		return strconv.FormatFloat(math.Round(n*10)/10, 'f', -1, 64)
	}
	return strconv.FormatFloat(math.Round(n), 'f', -1, 64)
}

// Duration is two units at most: "51s", "3m 4s", "2h 48m", "19d 4h".
func Duration(s float64) string {
	if s < 0 {
		s = 0
	}
	t := int64(s)
	d, h, m := t/86400, t%86400/3600, t%3600/60
	switch {
	case t < 60:
		return fmt.Sprintf("%ds", t)
	case d > 0:
		return fmt.Sprintf("%dd %dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm %ds", m, t%60)
}

// Count groups thousands: "21,258".
func Count(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		return "-" + s
	}
	return s
}
