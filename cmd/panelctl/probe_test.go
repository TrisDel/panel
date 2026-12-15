package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"panel/internal/firstboot"
)

/* A fake network for probeUntilLease: which ports have a carrier in which
 * round, and in which round each starts answering DHCP. Round numbers
 * start at 1, as the rounds do. */
type fakeNet struct {
	round      int
	carrierAt  map[string]int // port -> first round with a carrier
	answersAt  map[string]int // port -> first round a DHCP server answers
	asked      map[string]int // port -> times asked
	progressed []int
}

func (f *fakeNet) ports() ([]firstboot.Port, error) {
	f.round++
	var out []firstboot.Port
	for _, name := range []string{"enp1s0", "enp2s0"} {
		at, ok := f.carrierAt[name]
		out = append(out, firstboot.Port{Name: name, Up: true, Carrier: ok && f.round >= at})
	}
	return out, nil
}

func (f *fakeNet) ask(name string) (string, bool, error) {
	f.asked[name]++
	if at, ok := f.answersAt[name]; ok && f.round >= at {
		return "192.168.122.45", true, nil
	}
	return "", false, nil
}

func init() { retryPause = 0 }

func (f *fakeNet) run() ([]firstboot.Probe, int, error) {
	return probeUntilLease(f.ports, f.ask, probeRounds, 0,
		func(r int) { f.progressed = append(f.progressed, r) })
}

func newNet() *fakeNet {
	return &fakeNet{carrierAt: map[string]int{}, answersAt: map[string]int{}, asked: map[string]int{}}
}

func leased(probes []firstboot.Probe) []string {
	var out []string
	for _, p := range probes {
		if p.Lease {
			out = append(out, p.Name)
		}
	}
	return out
}

/* THE VM AT 1.91.4, with the retry: the uplink's DHCP answers only on the
 * third ask. Asking once decided "no uplink" and put the house side on
 * the uplink; asking again finds it. */
func TestASlowDHCPServerIsStillFound(t *testing.T) {
	f := newNet()
	f.carrierAt["enp1s0"], f.carrierAt["enp2s0"] = 1, 1
	f.answersAt["enp1s0"] = 3
	probes, rounds, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got := leased(probes); len(got) != 1 || got[0] != "enp1s0" {
		t.Fatalf("leased = %v, want [enp1s0]", got)
	}
	if rounds != 3 {
		t.Errorf("rounds = %d, want 3", rounds)
	}
	a := firstboot.Decide(probes)
	if a.WAN != "enp1s0" || a.LAN != "enp2s0" || a.Guessed {
		t.Errorf("decided WAN=%q LAN=%q guessed=%v, want enp1s0/enp2s0, not guessed",
			a.WAN, a.LAN, a.Guessed)
	}
}

/* An answer in the first round ends it: nothing is asked twice and no
 * time is added to a boot that did not need it. */
func TestAPromptAnswerIsNotAskedAgain(t *testing.T) {
	f := newNet()
	f.carrierAt["enp1s0"], f.carrierAt["enp2s0"] = 1, 1
	f.answersAt["enp1s0"] = 1
	_, rounds, _ := f.run()
	if rounds != 1 || len(f.progressed) != 0 || f.asked["enp1s0"] != 1 {
		t.Fatalf("rounds=%d progress=%v asked=%v, want one round and no retry",
			rounds, f.progressed, f.asked)
	}
}

/* A link that comes up after the first round is asked too. Before, the
 * wait ended at the FIRST carrier on any port and the rest were judged
 * on what they were at that instant. */
func TestALinkThatComesUpLateIsAsked(t *testing.T) {
	f := newNet()
	f.carrierAt["enp2s0"] = 1
	f.carrierAt["enp1s0"] = 2
	f.answersAt["enp1s0"] = 2
	probes, _, _ := f.run()
	if got := leased(probes); len(got) != 1 || got[0] != "enp1s0" {
		t.Fatalf("leased = %v, want the late link enp1s0", got)
	}
}

/* Nothing ever answers: every round is spent, and what comes back is a
 * guess that says so -- the fallback, not a silent decision. */
func TestNobodyAnsweringEndsInAGuess(t *testing.T) {
	f := newNet()
	f.carrierAt["enp1s0"], f.carrierAt["enp2s0"] = 1, 1
	probes, rounds, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if rounds != probeRounds || f.asked["enp1s0"] != probeRounds {
		t.Fatalf("rounds=%d asked=%v, want every round spent", rounds, f.asked)
	}
	if want := []int{2, 3, 4}; len(f.progressed) != len(want) {
		t.Errorf("progress reported for rounds %v, want %v", f.progressed, want)
	}
	if !firstboot.Decide(probes).Guessed {
		t.Error("no lease after every round, and the result is not marked as a guess")
	}
}

/* A probe that cannot run is a broken image, not a quiet network, and is
 * raised rather than retried into a guess. */
func TestAProbeThatCannotRunIsAnError(t *testing.T) {
	ports := func() ([]firstboot.Port, error) {
		return []firstboot.Port{{Name: "enp1s0", Up: true, Carrier: true}}, nil
	}
	ask := func(string) (string, bool, error) { return "", false, errors.New("exec: not found") }
	if _, _, err := probeUntilLease(ports, ask, probeRounds, 0, func(int) {}); err == nil {
		t.Fatal("a probe that could not run was folded into \"no lease\"")
	}
}

/* THE ACTUAL CAUSE ON THE VM AT 1.91.4: a probe that died without asking
 * (dhcpcd's lock, taken by the probe on the other port) was read as "no
 * lease" on the uplink. Now a probe that could not ask is tried again, and
 * the uplink's lease is found in the same round. */
func TestAProbeThatCouldNotAskIsAskedAgain(t *testing.T) {
	f := newNet()
	f.carrierAt["enp1s0"], f.carrierAt["enp2s0"] = 1, 1
	f.answersAt["enp1s0"] = 1
	failuresLeft := 1
	ask := func(name string) (string, bool, error) {
		if name == "enp1s0" && failuresLeft > 0 {
			failuresLeft--
			return "", false, errors.New("the DHCP client exited without asking: main: pidfile_lock -1: Operation canceled")
		}
		return f.ask(name)
	}
	probes, rounds, err := probeUntilLease(f.ports, ask, probeRounds, 0, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := leased(probes); len(got) != 1 || got[0] != "enp1s0" || rounds != 1 {
		t.Fatalf("leased=%v rounds=%d, want enp1s0 found in the first round", got, rounds)
	}
}

/* The wording each client uses when it has asked, recorded from the real
 * clients on a veth pair with dnsmasq -- and the lock failure, which has
 * none of them. */
func TestEvidenceOfAskingIsRecognised(t *testing.T) {
	asked := map[string]string{
		"dhcpcd":   "wan0: soliciting a DHCP lease\ntimed out\ndhcpcd exited\n",
		"dhclient": "DHCPDISCOVER on lan0 to 255.255.255.255 port 67 interval 3\nNo DHCPOFFERS received.\n",
		"udhcpc":   "udhcpc: broadcasting discover\nudhcpc: broadcasting discover\n",
	}
	for client, out := range asked {
		if !askedForALease(out) {
			t.Errorf("%s asked and it was not recognised:\n%s", client, out)
		}
	}
	if askedForALease("dhcpcd-10.0.6 starting\nmain: pidfile_lock -1: Operation canceled\ndhcpcd exited\n") {
		t.Error("dhcpcd's lock failure was taken as having asked")
	}
}

/* THE VM AT 1.91.5: dhcpcd, finding no server on the house-side port,
 * gave itself 169.254.85.119 and exited 0, and detection called that port
 * the uplink. A self-assigned address is the opposite of the evidence. */
func TestALinkLocalAddressIsNotALease(t *testing.T) {
	for _, addr := range []string{"169.254.85.119", "169.254.0.1", "", "0.0.0.0", "127.0.0.1", "fe80::1", "rubbish"} {
		if isALease(addr) {
			t.Errorf("%q was taken as a DHCP lease", addr)
		}
	}
	for _, addr := range []string{"192.168.122.45", "10.0.0.5", "100.64.1.2", "81.2.69.160"} {
		if !isALease(addr) {
			t.Errorf("%q, a real lease, was refused", addr)
		}
	}
}

/* THE VM AT 1.91.6: a dhcpcd probe on a port with no DHCP server ran for
 * minutes, with privilege-separation children, and the boot waited on it.
 * A probe that does not end is ended -- all of it -- and what it said is
 * kept, so "it asked and nothing answered" is still the answer. */
func TestAProbeThatNeverEndsIsKilledWithItsChildren(t *testing.T) {
	prev := probeKillAfter
	probeKillAfter = 500 * time.Millisecond
	defer func() { probeKillAfter = prev }()

	pidFile := filepath.Join(t.TempDir(), "child")
	script := `echo "enp2s0: soliciting a DHCP lease"; sleep 60 & echo $! > ` + pidFile + `; sleep 60`
	start := time.Now()
	out, err := runProbe("sh", []string{"-c", script})
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the probe was not stopped: took %s", took)
	}
	if err == nil {
		t.Fatal("a killed probe reported success")
	}
	if !askedForALease(string(out)) {
		t.Fatalf("what the probe said before it was stopped was lost: %q", out)
	}
	// The child it forked must be gone too, or it holds the next probe's lock.
	time.Sleep(200 * time.Millisecond)
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 {
		t.Fatalf("the test's probe never wrote its child's pid: %q", b)
	}
	if stillRunning(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the probe's child process %d outlived it", pid)
	}
}

// A killed process whose parent is gone stays a zombie until PID 1 reaps
// it, and a container's PID 1 often never does. Kill(pid, 0) succeeds on a
// zombie, so it is not evidence of a survivor: /proc's state is.
func stillRunning(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return true
	}
	return s[i+2] != 'Z' && s[i+2] != 'X'
}

/* Stopping panelctl stops its probes. They run in their own process group,
 * out of reach of a Ctrl-C or of the boot's `timeout`, so panelctl must end
 * them itself -- this is what its signal handler calls. */
func TestStoppingPanelctlStopsTheProbeInFlight(t *testing.T) {
	prev := probeKillAfter
	probeKillAfter = time.Minute
	defer func() { probeKillAfter = prev }()

	finished := make(chan time.Duration, 1)
	start := time.Now()
	go func() {
		runProbe("sh", []string{"-c", "sleep 60 & sleep 60"})
		finished <- time.Since(start)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		n := 0
		liveProbes.Range(func(_, _ any) bool { n++; return true })
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the probe never registered as running")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopProbes()
	select {
	case took := <-finished:
		if took > 5*time.Second {
			t.Fatalf("the probe ran on for %s after it was stopped", took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stopping panelctl left the probe running")
	}
}
