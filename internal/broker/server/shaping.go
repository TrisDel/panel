package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/qos"
)

/* Sharing the line fairly (1.149.0; design/appliances.md, decision 228):
 * the choice, kept beside the firewall's state (shaping.json), put in place
 * by package qos's plan -- CAKE going out on the WAN and coming in through
 * an IFB, and a table of its own marking each device's priority -- and
 * kept in place: every half minute, ended boosts go back and what should
 * be there is checked to be. Only on a router.
 *
 * Measuring the line (the operator's choice: "Measure, and let me
 * adjust"): a minute's downloading and uploading against a speed-test
 * server, with the shaping taken off while it runs -- shaped, the line
 * would read as the shaping. */

const shapingFile = "shaping.json"

// ShapingConfig is what it needs.
type ShapingConfig struct {
	StateDir string
	NftPath  string
	IPPath   string
	TcPath   string
	// Available says the machine routes devices' traffic: Router on, a LAN known.
	Available func() bool
	// Wan and Lan are the ports as they are now.
	Wan func(ctx context.Context) string
	Lan func() string
	// SpeedTest is the speed-test server: GET <url>/__down?bytes=N and POST <url>/__up.
	SpeedTest string
	// MeasureFor is how long each direction is measured (a test's to shorten).
	MeasureFor time.Duration
	// ProcStat is /proc/stat, for how busy the cores are during the trial (1.200.0).
	ProcStat string
	Now      func() time.Time
	Every    time.Duration
	Logger   *log.Logger
}

// Shaping is the subject.
type Shaping struct {
	cfg ShapingConfig
	mu  sync.Mutex // the model and what is in place
	// applied is the plan in place, by signature; "" for none.
	applied string
	// measuring: a measurement is running; measure is its state for the page.
	measuring atomic.Bool
	// trialing: the trial has sharing on while measuring; the reconciler leaves it.
	trialing atomic.Bool
	mmu      sync.Mutex
	measure  map[string]any
}

// NewShaping makes it.
func NewShaping(cfg ShapingConfig) *Shaping {
	if cfg.NftPath == "" {
		cfg.NftPath = "nft"
	}
	if cfg.IPPath == "" {
		cfg.IPPath = "ip"
	}
	if cfg.TcPath == "" {
		cfg.TcPath = "tc"
	}
	if cfg.SpeedTest == "" {
		cfg.SpeedTest = "https://speed.cloudflare.com"
	}
	if cfg.MeasureFor == 0 {
		cfg.MeasureFor = 10 * time.Second
	}
	if cfg.ProcStat == "" {
		cfg.ProcStat = "/proc/stat"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Every == 0 {
		cfg.Every = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	return &Shaping{cfg: cfg}
}

func (s *Shaping) path() string { return s.cfg.StateDir + "/" + shapingFile }

func (s *Shaping) load() qos.Model {
	var m qos.Model
	if b, err := os.ReadFile(s.path()); err == nil {
		json.Unmarshal(b, &m)
	}
	if m.Devices == nil {
		m.Devices = map[string]qos.Device{}
	}
	return m
}

func (s *Shaping) save(m qos.Model) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return installFile(s.path(), b, 0o640)
}

func (s *Shaping) available() bool { return s.cfg.Available == nil || s.cfg.Available() }

/* Marking says the panel puts its priority marks on what comes in: sharing
 * the line is on and can be (1.227.0; the access points' Wi-Fi queues
 * follow them then). */
func (s *Shaping) Marking() bool {
	s.mu.Lock()
	m := s.load()
	s.mu.Unlock()
	/* Not while measuring: that pauses the marks for a minute, and changing
	 * an access point's queues can restart its Wi-Fi -- not worth twice. */
	return m.Enabled && s.available()
}

// tool is a command's argv with the configured path for its program.
func (s *Shaping) tool(argv []string) []string {
	out := append([]string{}, argv...)
	switch out[0] {
	case "ip":
		out[0] = s.cfg.IPPath
	case "tc":
		out[0] = s.cfg.TcPath
	case "nft":
		out[0] = s.cfg.NftPath
	}
	return out
}

func (s *Shaping) run(ctx context.Context, argv []string, stdin string) error {
	argv = s.tool(argv)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", strings.Join(argv[1:], " "), msg)
	}
	return nil
}

/* apply puts in place what the model says, or takes it away; with s.mu
 * held. A failure part-way takes everything away again: a WAN with CAKE
 * going out and nothing coming in is neither. */
func (s *Shaping) apply(ctx context.Context, m qos.Model) error {
	if s.trialing.Load() {
		return nil
	}
	wan := s.cfg.Wan(ctx)
	if !m.Enabled || !s.available() || s.measuring.Load() {
		return s.remove(ctx, wan)
	}
	return s.put(ctx, m, wan)
}

// put puts the model's plan in place, whatever else is going on; with s.mu held.
func (s *Shaping) put(ctx context.Context, m qos.Model, wan string) error {
	plan, err := qos.On(m, wan, s.cfg.Lan(), s.cfg.Now())
	if err != nil {
		s.remove(ctx, wan)
		return err
	}
	if plan.Signature() == s.applied && s.inPlace(ctx, wan, plan.UploadsOnly) {
		return nil
	}
	s.run(ctx, []string{"nft", "delete", "table", "inet", qos.TableName}, "")
	if err := s.run(ctx, []string{"nft", "-f", "-"}, plan.Nft); err != nil {
		s.remove(ctx, wan)
		return err
	}
	for _, c := range plan.Try {
		s.run(ctx, c, "")
	}
	for _, c := range plan.Run {
		if err := s.run(ctx, c, ""); err != nil {
			s.remove(ctx, wan)
			return err
		}
	}
	s.applied = plan.Signature()
	return nil
}

// remove takes it all away; with s.mu held.
func (s *Shaping) remove(ctx context.Context, wan string) error {
	had := s.applied != "" || s.tableThere(ctx)
	if !had {
		return nil
	}
	for _, c := range qos.Off(wan).Try {
		s.run(ctx, c, "")
	}
	s.run(ctx, []string{"nft", "delete", "table", "inet", qos.TableName}, "")
	s.applied = ""
	return nil
}

func (s *Shaping) tableThere(ctx context.Context) bool {
	return s.run(ctx, []string{"nft", "list", "table", "inet", qos.TableName}, "") == nil
}

/* inPlace says the queue and the table are still there: an interface
 * that went away and came back -- a USB adapter replugged -- has lost its
 * queue. */
func (s *Shaping) inPlace(ctx context.Context, wan string, uploadsOnly bool) bool {
	argv := s.tool([]string{"tc", "qdisc", "show", "dev", wan})
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	if err != nil || !bytes.Contains(out, []byte("cake")) {
		return false
	}
	if uploadsOnly {
		return s.tableThere(ctx)
	}
	argv = s.tool([]string{"tc", "qdisc", "show", "dev", qos.IFB})
	out, err = exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	if err != nil || !bytes.Contains(out, []byte("cake")) {
		return false
	}
	return s.tableThere(ctx)
}

// Reconcile ends boosts whose time has come and puts back what should be in place.
func (s *Shaping) Reconcile(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.load()
	if m.Expire(s.cfg.Now()) {
		if err := s.save(m); err != nil {
			s.cfg.Logger.Printf("WARNING: sharing the line: an ended boost could not be recorded: %v", err)
		}
	}
	return s.apply(ctx, m)
}

// Run reconciles every Every until ctx ends.
func (s *Shaping) Run(ctx context.Context) {
	t := time.NewTicker(s.cfg.Every)
	defer t.Stop()
	said := ""
	for {
		err := s.Reconcile(ctx)
		if msg := fmt.Sprint(err); err != nil && msg != said {
			s.cfg.Logger.Printf("WARNING: sharing the line: %v", err)
			said = msg
		} else if err == nil {
			said = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// State is what the page shows.
func (s *Shaping) State(ctx context.Context) map[string]any {
	s.mu.Lock()
	m := s.load()
	applied := s.applied != ""
	s.mu.Unlock()
	now := s.cfg.Now()
	devices := map[string]any{}
	for mac, d := range m.Devices {
		level := m.LevelOf(mac, now)
		if level == qos.Normal {
			continue
		}
		e := map[string]any{"level": level, "by": d.By}
		if d.Until != nil && now.Before(*d.Until) {
			e["until"] = d.Until
			e["was"] = d.Was
		}
		devices[mac] = e
	}
	out := map[string]any{
		"available": s.available(),
		"enabled":   m.Enabled,
		"applied":   applied,
		"down_kbit": m.DownKbit, "up_kbit": m.UpKbit,
		"uploads_only":     m.UploadsOnly,
		"shaped_down_kbit": qos.Shaped(m.DownKbit), "shaped_up_kbit": qos.Shaped(m.UpKbit),
		"percent": qos.ShapedPercent,
		"devices": devices,
	}
	if !m.Measured.IsZero() {
		out["measured"] = m.Measured
	}
	if m.Trial != nil {
		out["trial"] = m.Trial
	}
	s.mmu.Lock()
	if s.measure != nil {
		out["measure"] = s.measure
	}
	s.mmu.Unlock()
	return out
}

// Set switches sharing on or off, and sets the line's speeds (0: unchanged).
func (s *Shaping) Set(ctx context.Context, enabled *bool, downKbit, upKbit int, uploadsOnly *bool) string {
	if !s.available() {
		return "only a router shares its line: this machine routes nobody's traffic"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.load()
	if downKbit > 0 {
		m.DownKbit, m.Measured = downKbit, time.Time{}
	}
	if upKbit > 0 {
		m.UpKbit, m.Measured = upKbit, time.Time{}
	}
	if enabled != nil {
		m.Enabled = *enabled
	}
	if uploadsOnly != nil {
		m.UploadsOnly = *uploadsOnly
	}
	if downKbit > 0 || upKbit > 0 {
		m.Trial = nil // speeds typed in: the trial was of other ones
	}
	if m.Enabled {
		if p := m.Check(); p != "" {
			return p
		}
	}
	if err := s.save(m); err != nil {
		return "it could not be recorded: " + err.Error()
	}
	if err := s.apply(ctx, m); err != nil {
		return "it was recorded and could not be put in place: " + err.Error()
	}
	return ""
}

// Priority sets a device's level; boost > 0 makes it High for that long, then back.
func (s *Shaping) Priority(ctx context.Context, mac, level string, boost time.Duration, by string) string {
	mac = strings.ToLower(mac)
	if !qos.ValidMAC(mac) {
		return "that is not a device's hardware address"
	}
	if !s.available() {
		return "only a router shares its line: this machine routes nobody's traffic"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.load()
	now := s.cfg.Now()
	switch {
	case boost > 0:
		if boost > qos.MaxBoost {
			return "a boost lasts at most a day"
		}
		until := now.Add(boost).UTC()
		was := m.LevelOf(mac, now)
		if d, ok := m.Devices[mac]; ok && d.Until != nil {
			was = d.Was // boosting a boost keeps what it goes back to
			if was == "" {
				was = qos.Normal
			}
		}
		m.Devices[mac] = qos.Device{Level: qos.High, Until: &until, Was: was, By: by, At: now.UTC()}
	case level == qos.Normal:
		delete(m.Devices, mac)
	case level == qos.High || level == qos.Low:
		m.Devices[mac] = qos.Device{Level: level, By: by, At: now.UTC()}
	default:
		return "a priority is high, normal or low"
	}
	if err := s.save(m); err != nil {
		return "it could not be recorded: " + err.Error()
	}
	if err := s.apply(ctx, m); err != nil {
		return "it was recorded and could not be put in place: " + err.Error()
	}
	return ""
}

/* Measure measures the line, in the background; the page follows it in
 * State. The shaping is taken off while it runs and put back after. */
func (s *Shaping) Measure(by string) string {
	if !s.available() {
		return "only a router shares its line: this machine routes nobody's traffic"
	}
	if !s.measuring.CompareAndSwap(false, true) {
		return "the line is being measured already"
	}
	s.setMeasure(map[string]any{"step": "download", "started": s.cfg.Now().UTC()})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*s.cfg.MeasureFor+60*time.Second)
		defer cancel()
		s.mu.Lock()
		s.apply(ctx, s.load()) // measuring: takes it off
		s.mu.Unlock()
		down, derr := s.measureDown(ctx)
		var up int
		var uerr error
		if derr == nil {
			s.setMeasure(map[string]any{"step": "upload", "down_kbit": down})
			up, uerr = s.measureUp(ctx)
		}
		var trial *qos.Trial
		if derr == nil && uerr == nil {
			trial = s.trial(ctx, down, up)
		}
		s.measuring.Store(false)
		s.mu.Lock()
		m := s.load()
		if derr == nil && uerr == nil {
			m.DownKbit, m.UpKbit, m.Measured = down, up, s.cfg.Now().UTC()
			m.Trial = trial
			s.save(m)
			s.cfg.Logger.Printf("the line measured by %s: %d kbit/s down, %d kbit/s up", by, down, up)
			if trial != nil {
				s.cfg.Logger.Printf("and with sharing on: %d kbit/s down (busiest core %d%%), %d up (%d%%): %s",
					trial.DownKbit, trial.DownCore, trial.UpKbit, trial.UpCore, trial.Advice)
			}
			s.setMeasure(map[string]any{"step": "done", "down_kbit": down, "up_kbit": up})
		} else {
			err := derr
			if err == nil {
				err = uerr
			}
			s.setMeasure(map[string]any{"step": "failed", "problem": "the line could not be measured: " + err.Error()})
		}
		if err := s.apply(ctx, m); err != nil {
			s.cfg.Logger.Printf("WARNING: sharing the line, after measuring it: %v", err)
		}
		s.mu.Unlock()
	}()
	return ""
}

/* trial measures the line again with sharing on, both ways, at the speeds
 * just measured (1.200.0; the operator: "after enabling shaping do another
 * test to see how much CPU it hits and if the speeds are achieved"). Not
 * every box can queue a fast line fairly: the R5S made 909 Mb/s 200
 * before its ports' work was spread over its cores. nil when it could not
 * be put in place or measured -- the plain measurement still stands. */
func (s *Shaping) trial(ctx context.Context, down, up int) *qos.Trial {
	m := s.load()
	m.DownKbit, m.UpKbit, m.Enabled, m.UploadsOnly = down, up, true, false
	if m.Check() != "" {
		return nil
	}
	wan := s.cfg.Wan(ctx)
	s.mu.Lock()
	s.trialing.Store(true)
	err := s.put(ctx, m, wan)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.trialing.Store(false)
		s.remove(ctx, wan)
		s.mu.Unlock()
	}()
	if err != nil {
		s.cfg.Logger.Printf("WARNING: sharing the line could not be tried: %v", err)
		return nil
	}
	s.setMeasure(map[string]any{"step": "shaped-download", "down_kbit": down, "up_kbit": up})
	before := readCPUTimes(s.cfg.ProcStat)
	sdown, err := s.measureDown(ctx)
	downCore := busiestCore(before, readCPUTimes(s.cfg.ProcStat))
	if err != nil {
		return nil
	}
	s.setMeasure(map[string]any{"step": "shaped-upload", "down_kbit": down, "up_kbit": up})
	before = readCPUTimes(s.cfg.ProcStat)
	sup, err := s.measureUp(ctx)
	upCore := busiestCore(before, readCPUTimes(s.cfg.ProcStat))
	if err != nil {
		return nil
	}
	return &qos.Trial{At: s.cfg.Now().UTC(), DownKbit: sdown, UpKbit: sup, DownCore: downCore, UpCore: upCore,
		Advice: qos.Advise(m, sdown, sup)}
}

// cpuTimes is each core's busy and total time, from /proc/stat's cpuN lines.
type cpuTimes map[string][2]uint64

func readCPUTimes(path string) cpuTimes {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := cpuTimes{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") || f[0] == "cpu" {
			continue
		}
		var busy, total uint64
		for i, v := range f[1:] {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				continue
			}
			total += n
			if i != 3 && i != 4 { // idle and iowait
				busy += n
			}
		}
		out[f[0]] = [2]uint64{busy, total}
	}
	return out
}

// busiestCore is the busiest core's use between two readings, percent.
func busiestCore(a, b cpuTimes) int {
	most := 0
	for cpu, x := range b {
		y, ok := a[cpu]
		if !ok || x[1] <= y[1] {
			continue
		}
		if p := int((x[0] - y[0]) * 100 / (x[1] - y[1])); p > most {
			most = p
		}
	}
	return most
}

func (s *Shaping) setMeasure(m map[string]any) {
	s.mmu.Lock()
	s.measure = m
	s.mmu.Unlock()
}

// streams is how many connections each direction is measured over: one
// TCP connection does not fill a fast line.
const streams = 4

/* measureDown downloads for MeasureFor over several connections and says
 * the rate, kbit/s, of all but the first two seconds (TCP's slow start). */
func (s *Shaping) measureDown(ctx context.Context) (int, error) {
	return s.measureDir(ctx, func(ctx context.Context, count func(int)) error {
		/* One piece after another, each of chunkBytes, until the time is
		 * up: Cloudflare's test refuses a piece of 100 MB or more with 403
		 * (the operator's Pi, at 1.149.0, asked for 1 GB). */
		buf := make([]byte, 64<<10)
		for ctx.Err() == nil {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				fmt.Sprintf("%s/__down?bytes=%d", s.cfg.SpeedTest, chunkBytes), nil)
			if err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return nil // the time is up
				}
				return err
			}
			if resp.StatusCode != http.StatusOK {
				resp.Body.Close()
				return fmt.Errorf("the speed-test server answered %s", resp.Status)
			}
			for {
				n, err := resp.Body.Read(buf)
				count(n)
				if err != nil {
					break // this piece's end, or the time is up
				}
			}
			resp.Body.Close()
		}
		return nil
	})
}

// measureUp is measureDown's other way: sending, a piece of chunkBytes at a time.
func (s *Shaping) measureUp(ctx context.Context) (int, error) {
	return s.measureDir(ctx, func(ctx context.Context, count func(int)) error {
		for ctx.Err() == nil {
			body := &countingZeros{ctx: ctx, count: count, left: chunkBytes}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.SpeedTest+"/__up", body)
			if err != nil {
				return err
			}
			req.ContentLength = chunkBytes
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return nil // the time is up
				}
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("the speed-test server answered %s", resp.Status)
			}
		}
		return nil
	})
}

// chunkBytes is the size of each piece asked for or sent: under what the test allows.
const chunkBytes = 25_000_000

type countingZeros struct {
	ctx   context.Context
	count func(int)
	left  int
}

func (z *countingZeros) Read(p []byte) (int, error) {
	if z.ctx.Err() != nil || z.left <= 0 {
		return 0, io.EOF
	}
	if len(p) > 64<<10 {
		p = p[:64<<10]
	}
	if len(p) > z.left {
		p = p[:z.left]
	}
	clear(p)
	z.left -= len(p)
	z.count(len(p))
	return len(p), nil
}

func (s *Shaping) measureDir(ctx context.Context, stream func(ctx context.Context, count func(int)) error) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.MeasureFor)
	defer cancel()
	start := time.Now()
	warm := s.cfg.MeasureFor / 5
	var counted atomic.Int64
	count := func(n int) {
		if time.Since(start) >= warm {
			counted.Add(int64(n))
		}
	}
	errs := make(chan error, streams)
	for i := 0; i < streams; i++ {
		go func() { errs <- stream(ctx, count) }()
	}
	var first error
	for i := 0; i < streams; i++ {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	elapsed := time.Since(start) - warm
	if counted.Load() == 0 {
		if first != nil {
			return 0, first
		}
		return 0, fmt.Errorf("nothing came through")
	}
	if elapsed <= 0 {
		elapsed = time.Millisecond
	}
	return int(float64(counted.Load()) * 8 / 1000 / elapsed.Seconds()), nil
}

/* RegisterShapingVerbs adds core.shaping.*: the web tier's alone (CoreOnly),
 * which decides who may. */
func RegisterShapingVerbs(reg *Registry, s *Shaping) {
	needs := []UnveilPath{{Path: s.cfg.StateDir, Perms: "rwc"}}
	reg.Add(&Verb{
		Name: "core.shaping.state", Module: "core", CoreOnly: true, Needs: needs,
		Summary: "Whether the line is shared fairly, its speeds, and the devices with a priority.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return s.State(ctx), nil
		},
	})
	reg.Add(&Verb{
		Name: "core.shaping.set", Module: "core", CoreOnly: true, Mutates: true, Needs: needs,
		Summary: "Switch sharing the line fairly on or off, and set its speeds.",
		Validate: func(args json.RawMessage) error {
			_, err := shapingSetArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := shapingSetArgs(args)
			var parts []string
			if a.Enabled != nil {
				parts = append(parts, map[bool]string{true: "switched sharing the line on", false: "switched sharing the line off"}[*a.Enabled])
			}
			if a.DownKbit > 0 || a.UpKbit > 0 {
				parts = append(parts, fmt.Sprintf("set the line to %d kbit/s down, %d up", a.DownKbit, a.UpKbit))
			}
			if a.UploadsOnly != nil {
				parts = append(parts, map[bool]string{true: "shared uploads only", false: "shared downloads and uploads"}[*a.UploadsOnly])
			}
			return strings.Join(parts, "; ")
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := shapingSetArgs(req.Args)
			if err != nil {
				return nil, err
			}
			if p := s.Set(ctx, a.Enabled, a.DownKbit, a.UpKbit, a.UploadsOnly); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.shaping.priority", Module: "core", CoreOnly: true, Mutates: true, Needs: needs,
		Summary: "Give a device a priority on the line, or a boost for a while.",
		Validate: func(args json.RawMessage) error {
			_, err := shapingPriorityArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := shapingPriorityArgs(args)
			if a.BoostMinutes > 0 {
				return fmt.Sprintf("boosted %s for %d minutes", a.MAC, a.BoostMinutes)
			}
			return "gave " + a.MAC + " " + a.Level + " priority"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := shapingPriorityArgs(req.Args)
			if err != nil {
				return nil, err
			}
			if p := s.Priority(ctx, a.MAC, a.Level, time.Duration(a.BoostMinutes)*time.Minute, req.Actor.User); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.shaping.measure", Module: "core", CoreOnly: true, Mutates: true, Needs: needs,
		Summary:  "Measure the line's speeds, for sharing it.",
		Validate: osNoArgs,
		Detail:   func(json.RawMessage) string { return "measured the line" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if p := s.Measure(req.Actor.User); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}

type shapingSet struct {
	Enabled     *bool `json:"enabled"`
	DownKbit    int   `json:"down_kbit"`
	UpKbit      int   `json:"up_kbit"`
	UploadsOnly *bool `json:"uploads_only"`
}

func shapingSetArgs(args json.RawMessage) (shapingSet, error) {
	var a shapingSet
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return a, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	if a.DownKbit < 0 || a.UpKbit < 0 || a.DownKbit > 100_000_000 || a.UpKbit > 100_000_000 {
		return a, proto.Errorf(proto.CodeBadArgs, "a speed is between 0 and 100 Gbit/s, in kbit/s")
	}
	return a, nil
}

type shapingPriority struct {
	MAC          string `json:"mac"`
	Level        string `json:"level"`
	BoostMinutes int    `json:"boost_minutes"`
}

func shapingPriorityArgs(args json.RawMessage) (shapingPriority, error) {
	var a shapingPriority
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return a, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	a.MAC = strings.ToLower(a.MAC)
	if !qos.ValidMAC(a.MAC) {
		return a, proto.Errorf(proto.CodeBadArgs, "mac: not a hardware address")
	}
	if a.BoostMinutes < 0 || a.BoostMinutes > int(qos.MaxBoost/time.Minute) {
		return a, proto.Errorf(proto.CodeBadArgs, "boost_minutes: between 1 and a day")
	}
	if a.BoostMinutes == 0 {
		switch a.Level {
		case qos.High, qos.Normal, qos.Low:
		default:
			return a, proto.Errorf(proto.CodeBadArgs, "level: high, normal or low")
		}
	}
	return a, nil
}
