package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/qos"
)

// shapingFixture is a Shaping whose ip, tc and nft only write down what they were asked.
type shapingFixture struct {
	s     *Shaping
	dir   string
	log   string
	avail bool
	now   time.Time
}

func newShapingFixture(t *testing.T) *shapingFixture {
	t.Helper()
	f := &shapingFixture{dir: t.TempDir(), avail: true, now: time.Date(2026, 10, 8, 20, 0, 0, 0, time.UTC)}
	f.log = filepath.Join(f.dir, "ran")
	table := filepath.Join(f.dir, "table")
	tool := filepath.Join(f.dir, "tool")
	/* nft keeps a file for the table; tc says "cake" once a cake is
	 * put on; everything is written down, with nft -f's input. */
	os.WriteFile(tool, []byte(`#!/bin/sh
name=$(basename "$0")
echo "$name $*" >> `+f.log+`
case "$name $*" in
"nft -f -") cat > `+table+`; echo "--- table" >> `+f.log+`; cat `+table+` >> `+f.log+`;;
"nft list table"*) [ -f `+table+` ];;
"nft delete table"*) [ -f `+table+` ] && rm `+table+`;;
"tc qdisc show"*) [ -f `+table+` ] && echo "qdisc cake 8001: root";;
esac
exit 0
`), 0o755)
	for _, n := range []string{"ip", "tc", "nft"} {
		os.Symlink(tool, filepath.Join(f.dir, n))
	}
	f.s = NewShaping(ShapingConfig{
		StateDir: f.dir, NftPath: filepath.Join(f.dir, "nft"), IPPath: filepath.Join(f.dir, "ip"), TcPath: filepath.Join(f.dir, "tc"),
		Available: func() bool { return f.avail },
		Wan:       func(context.Context) string { return "eth0" },
		Lan:       func() string { return "wlan0" },
		Now:       func() time.Time { return f.now },
		Logger:    log.New(io.Discard, "", 0),
	})
	return f
}

func (f *shapingFixture) ran(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(f.log)
	os.Remove(f.log)
	return string(b)
}

/* Switched on, the line is shaped both ways and the devices marked;
 * a priority changes the table; switched off, it is all taken away
 * (1.149.0, decision 228). */
func TestSharingTheLineIsPutInPlaceAndTakenAway(t *testing.T) {
	f := newShapingFixture(t)
	ctx := context.Background()
	on := true
	if p := f.s.Set(ctx, &on, 0, 0, nil); !strings.Contains(p, "speeds are needed") {
		t.Fatalf("on with no speeds: %q", p)
	}
	if p := f.s.Set(ctx, &on, 100000, 20000, nil); p != "" {
		t.Fatal(p)
	}
	ran := f.ran(t)
	for _, want := range []string{"nft -f -", "table inet panel_qos", "ip link add panelifb type ifb",
		"tc qdisc replace dev eth0 root cake bandwidth 18000kbit", "tc qdisc replace dev panelifb root cake bandwidth 90000kbit"} {
		if !strings.Contains(ran, want) {
			t.Errorf("did not run %q:\n%s", want, ran)
		}
	}
	// Nothing changed: the reconcile leaves it be.
	f.s.Reconcile(ctx)
	if ran := f.ran(t); strings.Contains(ran, "nft -f") || strings.Contains(ran, "replace") {
		t.Errorf("put in place again with nothing changed:\n%s", ran)
	}
	if p := f.s.Priority(ctx, "AA:BB:CC:DD:EE:01", qos.High, 0, "robin"); p != "" {
		t.Fatal(p)
	}
	if ran := f.ran(t); !strings.Contains(ran, "elements = { aa:bb:cc:dd:ee:01 }") {
		t.Errorf("the device is not in the table:\n%s", ran)
	}
	st := f.s.State(ctx)
	if st["enabled"] != true || st["applied"] != true || st["shaped_down_kbit"] != 90000 {
		t.Errorf("state %v", st)
	}
	if d := st["devices"].(map[string]any)["aa:bb:cc:dd:ee:01"].(map[string]any); d["level"] != "high" || d["by"] != "robin" {
		t.Errorf("the device %v", d)
	}
	off := false
	if p := f.s.Set(ctx, &off, 0, 0, nil); p != "" {
		t.Fatal(p)
	}
	ran = f.ran(t)
	for _, want := range []string{"tc qdisc del dev eth0 root", "tc qdisc del dev eth0 ingress", "ip link del panelifb", "nft delete table inet panel_qos"} {
		if !strings.Contains(ran, want) {
			t.Errorf("off did not run %q:\n%s", want, ran)
		}
	}
	// Not a router: refused, and nothing is left in place.
	f.avail = false
	if p := f.s.Priority(ctx, "aa:bb:cc:dd:ee:02", qos.Low, 0, "x"); !strings.Contains(p, "only a router") {
		t.Errorf("not a router: %q", p)
	}
	if p := f.s.Set(ctx, &on, 0, 0, nil); !strings.Contains(p, "only a router") {
		t.Errorf("not a router: %q", p)
	}
}

/* Put back when it went away -- a WAN adapter replugged loses its queue --
 * and taken away when Router goes off. */
func TestSharingIsKeptInPlace(t *testing.T) {
	f := newShapingFixture(t)
	ctx := context.Background()
	on := true
	f.s.Set(ctx, &on, 100000, 20000, nil)
	f.ran(t)
	os.Remove(filepath.Join(f.dir, "table")) // the kernel lost it
	f.s.Reconcile(ctx)
	if ran := f.ran(t); !strings.Contains(ran, "nft -f -") || !strings.Contains(ran, "cake bandwidth 18000kbit") {
		t.Errorf("not put back:\n%s", ran)
	}
	f.avail = false
	f.s.Reconcile(ctx)
	if ran := f.ran(t); !strings.Contains(ran, "nft delete table inet panel_qos") {
		t.Errorf("Router off, and left in place:\n%s", ran)
	}
	/* Switched off while the broker was down: what the last one put in
	 * place is found and taken away by the next. */
	f.avail = true
	f.s.Reconcile(ctx)
	off := false
	f.s.Set(ctx, &off, 0, 0, nil)
	os.WriteFile(filepath.Join(f.dir, "table"), []byte("table inet panel_qos {}"), 0o644)
	f.ran(t)
	again := NewShaping(f.s.cfg)
	again.Reconcile(ctx)
	if ran := f.ran(t); !strings.Contains(ran, "tc qdisc del dev eth0 root") {
		t.Errorf("left in place by a broker before this one:\n%s", ran)
	}
}

// A boost is High for its time, then back to what it was, by itself.
func TestABoostGoesBackByItself(t *testing.T) {
	f := newShapingFixture(t)
	ctx := context.Background()
	on := true
	f.s.Set(ctx, &on, 100000, 20000, nil)
	f.s.Priority(ctx, "aa:bb:cc:dd:ee:01", qos.Low, 0, "x")
	if p := f.s.Priority(ctx, "aa:bb:cc:dd:ee:01", "", 2*time.Hour, "x"); p != "" {
		t.Fatal(p)
	}
	d := f.s.State(ctx)["devices"].(map[string]any)["aa:bb:cc:dd:ee:01"].(map[string]any)
	if d["level"] != "high" || d["was"] != "low" || d["until"] == nil {
		t.Errorf("boosted: %v", d)
	}
	if p := f.s.Priority(ctx, "aa:bb:cc:dd:ee:01", "", 25*time.Hour, "x"); p == "" {
		t.Error("a boost of more than a day")
	}
	// Boosted again before it ends: it still goes back to Low, not to High.
	f.now = f.now.Add(time.Hour)
	if p := f.s.Priority(ctx, "aa:bb:cc:dd:ee:01", "", 2*time.Hour, "x"); p != "" {
		t.Fatal(p)
	}
	f.ran(t)
	f.now = f.now.Add(2*time.Hour + time.Minute)
	f.s.Reconcile(ctx)
	if ran := f.ran(t); !strings.Contains(ran, "set low {\n\t\ttype ether_addr\n\t\telements = { aa:bb:cc:dd:ee:01 }") {
		t.Errorf("not back to Low:\n%s", ran)
	}
	if d := f.s.State(ctx)["devices"].(map[string]any)["aa:bb:cc:dd:ee:01"].(map[string]any); d["level"] != "low" || d["until"] != nil {
		t.Errorf("after: %v", d)
	}
	// And recorded so: the ended boost is gone from the file.
	if m := f.s.load(); m.Devices["aa:bb:cc:dd:ee:01"].Until != nil || m.Devices["aa:bb:cc:dd:ee:01"].Level != qos.Low {
		t.Errorf("the file keeps %+v", m.Devices["aa:bb:cc:dd:ee:01"])
	}
}

/* Measuring: the shaping taken off, a download and an upload over
 * several connections, the speeds kept -- and the shaping put back. */
func TestTheLineIsMeasured(t *testing.T) {
	var downs, ups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		/* As Cloudflare's does (the operator's Pi, 1.149.0): a piece of
		 * 100 MB or more is refused. */
		case "/__down":
			n, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
			if n >= 100_000_000 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			downs.Add(1)
			buf := make([]byte, 1<<20)
			for sent := 0; sent < n; sent += len(buf) {
				if _, err := w.Write(buf[:min(len(buf), n-sent)]); err != nil {
					return
				}
			}
		case "/__up":
			if r.ContentLength <= 0 || r.ContentLength >= 100_000_000 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			ups.Add(1)
			io.Copy(io.Discard, r.Body)
		}
	}))
	defer srv.Close()
	f := newShapingFixture(t)
	f.s.cfg.SpeedTest = srv.URL
	f.s.cfg.MeasureFor = 500 * time.Millisecond
	ctx := context.Background()
	on := true
	f.s.Set(ctx, &on, 1000, 100, nil)
	f.ran(t)
	if p := f.s.Measure("robin"); p != "" {
		t.Fatal(p)
	}
	/* Off while it measures: shaped, the line would read as the shaping. */
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(f.dir, "table")); err == nil {
		t.Error("the shaping is in place while the line is measured")
	}
	if p := f.s.Measure("robin"); !strings.Contains(p, "already") {
		t.Errorf("twice at once: %q", p)
	}
	deadline := time.Now().Add(10 * time.Second)
	var st map[string]any
	for time.Now().Before(deadline) {
		st = f.s.State(ctx)
		if m, _ := st["measure"].(map[string]any); m != nil && (m["step"] == "done" || m["step"] == "failed") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if downs.Load() < 5 || ups.Load() < 5 {
		t.Errorf("pieces asked for %d, sent %d: not one after another", downs.Load(), ups.Load())
	}
	m := st["measure"].(map[string]any)
	if m["step"] != "done" || st["down_kbit"].(int) <= 1000 || st["up_kbit"].(int) <= 100 || st["measured"] == nil {
		t.Fatalf("measured: %v", st)
	}
	ran := f.ran(t)
	if i, j := strings.Index(ran, "nft delete table"), strings.LastIndex(ran, "nft -f -"); i < 0 || j < i {
		t.Errorf("not taken off, then put back:\n%s", ran)
	}
	/* And tried with sharing on, both ways, at the speeds just measured
	 * (1.200.0): what it reached, how busy the busiest core was, and the
	 * advice. Against a server on this machine nothing is short of it. */
	tr, ok := st["trial"].(*qos.Trial)
	if !ok || tr.DownKbit <= 0 || tr.UpKbit <= 0 || tr.Advice != "fine" || tr.DownCore < 0 || tr.DownCore > 100 {
		t.Fatalf("trial: %+v", st["trial"])
	}
	if strings.Count(ran, "ip link add panelifb type ifb") < 2 {
		t.Errorf("not tried shaped, then put back as chosen:\n%s", ran)
	}
}

// Uploads only: no IFB, no ingress, CAKE going out; the reconciler finds it in place (1.200.0).
func TestSharingUploadsOnly(t *testing.T) {
	f := newShapingFixture(t)
	ctx := context.Background()
	on, yes := true, true
	if p := f.s.Set(ctx, &on, 900000, 47000, &yes); p != "" {
		t.Fatal(p)
	}
	ran := f.ran(t)
	if strings.Contains(ran, "ip link add") || strings.Contains(ran, "handle ffff: ingress") || strings.Contains(ran, "panelifb root") ||
		!strings.Contains(ran, "tc qdisc replace dev eth0 root cake bandwidth 42300kbit diffserv4 dual-srchost nat no-split-gso") ||
		!strings.Contains(ran, "tc qdisc del dev eth0 ingress") {
		t.Errorf("uploads only ran:\n%s", ran)
	}
	f.s.Reconcile(ctx)
	if again := f.ran(t); strings.Contains(again, "tc qdisc replace") {
		t.Errorf("put in place again though it was:\n%s", again)
	}
	if st := f.s.State(ctx); st["uploads_only"] != true {
		t.Errorf("state: %v", st)
	}
}

// The busiest core between two readings of /proc/stat.
func TestBusiestCore(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "stat")
	os.WriteFile(p, []byte("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 0 0 0 100 0 0 0 0 0 0\ncpu1 0 0 0 100 0 0 0 0 0 0\n"), 0o644)
	a := readCPUTimes(p)
	os.WriteFile(p, []byte("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 0 0 0 100 0 0 100 0 0 0\ncpu1 10 0 0 190 0 0 0 0 0 0\n"), 0o644)
	if got := busiestCore(a, readCPUTimes(p)); got != 100 {
		t.Errorf("busiest: %d", got)
	}
}
