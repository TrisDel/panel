package linuxsysinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

/* A /proc of the test's own: Jellyfin's container below its unit, Samba,
 * a person's SSH login, a kernel thread, and a command with a space and a
 * parenthesis in it. */
func fakeProc(t *testing.T, root string, ticks map[int]int) {
	t.Helper()
	w := func(pid int, comm, cgroup, cmdline string, rssPages int) {
		dir := filepath.Join(root, fmt.Sprint(pid))
		os.MkdirAll(dir, 0o755)
		// pid (comm) state ppid ... utime(14) stime(15) ... starttime(22) vsize(23) rss(24)
		stat := fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 %d 0 0 0 20 0 1 0 %d 1000 %d 0", pid, comm, ticks[pid], 100+pid, rssPages)
		os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
		os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o644)
		os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644)
	}
	w(10, "jellyfin", "0::/system.slice/panel-jellyfin.service/libpod-payload-abc/container\n", "jellyfin\x00", 1000)
	w(11, "ffmpeg", "0::/system.slice/panel-jellyfin.service/libpod-payload-abc/container\n", "ffmpeg\x00", 500)
	w(12, "conmon", "0::/system.slice/panel-jellyfin.service/supervisor\n", "conmon\x00", 10)
	w(20, "smbd", "0::/system.slice/smbd.service\n", "smbd\x00", 200)
	w(30, "bash", "0::/user.slice/user-1000.slice/session-3.scope\n", "-bash\x00", 50)
	w(40, "kworker/0:1", "0::/\n", "", 0)
	w(50, "odd (name) x", "0::/system.slice/odd.service\n", "odd\x00", 1)
}

func TestWhatIsUsingTheMachineIsByUnit(t *testing.T) {
	root := t.TempDir()
	ticks := map[int]int{10: 1000, 11: 500, 12: 1, 20: 10, 30: 5, 40: 7, 50: 0}
	fakeProc(t, root, ticks)
	clock := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	p := &Procs{Root: root, NCPU: 4, Hz: 100, now: func() time.Time { return clock },
		Name: func(unit string) string { return map[string]string{"panel-jellyfin.service": "Jellyfin"}[unit] },
		User: func(uid uint32) string { return "someone" }}
	p.Read() // the first look: nothing to compare with
	// Ten seconds on: Jellyfin used 200 ticks, ffmpeg 1200 (three of the four processors), smbd 4.
	ticks[10], ticks[11], ticks[20] = 1200, 1700, 14
	fakeProc(t, root, ticks)
	clock = clock.Add(10 * time.Second)
	got := p.Read()
	byName := map[string]Group{}
	for _, g := range got {
		byName[g.Name] = g
	}
	jf := byName["Jellyfin"]
	// (200+1200) ticks over 10 s x 100 Hz x 4 processors = 35%.
	if jf.Unit != "panel-jellyfin.service" || jf.CPU != 35 || jf.Count != 3 || jf.Mem != int64(1510*os.Getpagesize()) {
		t.Errorf("Jellyfin: %+v", jf)
	}
	if got[0].Name != "Jellyfin" || jf.Procs[0].Command != "ffmpeg" || jf.Procs[0].CPU != 30 {
		t.Errorf("not busiest first: %+v", got)
	}
	if g := byName["Shares (Samba)"]; g.CPU != 0.1 || g.Unit != "smbd.service" {
		t.Errorf("Samba: %+v", g)
	}
	if g := byName["People signed in (SSH)"]; g.Count != 1 || g.Unit != "" {
		t.Errorf("a login: %+v", g)
	}
	if g := byName["The kernel"]; g.Count != 1 || g.Procs[0].Command != "kworker/0:1" {
		t.Errorf("the kernel: %+v", g)
	}
	if g := byName["odd"]; g.Count != 1 || g.Procs[0].Command != "odd (name) x" || g.Procs[0].Mem != int64(os.Getpagesize()) {
		t.Errorf("a command with a parenthesis in it: %+v", g)
	}
	// A pid used again by a new process is not compared with the old one.
	ticks[20] = 5000
	fakeProc(t, root, ticks)
	st, _ := os.ReadFile(filepath.Join(root, "20", "stat"))
	os.WriteFile(filepath.Join(root, "20", "stat"), []byte(string(st[:len(st)-12])+" 999999 1000 200 0"), 0o644)
	clock = clock.Add(10 * time.Second)
	for _, g := range p.Read() {
		if g.Name == "Shares (Samba)" && g.CPU != 0 {
			t.Errorf("a new process with an old pid: %+v", g)
		}
	}
}

func TestAProcessIsPutInItsUnit(t *testing.T) {
	for cg, want := range map[string]string{
		"0::/system.slice/panel-trek.service/libpod-payload-1/x\n": "panel-trek.service",
		"0::/init.scope\n": "init.scope",
		"0::/user.slice/user-0.slice/session-1.scope\n": "session",
		"0::/\n": "",
		"":       "",
		"12:pids:/\n0::/system.slice/ssh.service\n": "ssh.service",
	} {
		if got := unitOf(cg); got != want {
			t.Errorf("%q: %q, want %q", cg, got, want)
		}
	}
}
