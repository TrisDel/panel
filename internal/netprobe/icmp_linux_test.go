//go:build linux

package netprobe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

/* dropToNetAdmin keeps only CAP_NET_ADMIN (12), as the net module does,
 * on this thread: sandbox.DropTo refuses in a binary that links cgo, as
 * this test's does through net, so the child locks its thread, drops
 * there, and pings from it. */
func dropToNetAdmin() error {
	runtime.LockOSThread()
	hdr := struct{ version, pid uint32 }{0x20080522, 0}
	data := [2]struct{ effective, permitted, inheritable uint32 }{{1 << 12, 1 << 12, 0}, {}}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return errno
	}
	return nil
}

/* The net module's echoes as it runs (1.145.1): capabilities dropped to
 * CAP_NET_ADMIN, as its main does (sandbox.DropTo). Where net.ipv4.ping_group_range leaves
 * out its group -- Linux's own "1 0", the operator's Pi -- no socket can
 * be had, and the failure says why rather than "operation not
 * permitted"; where the range has root's group (the broker's 0 0, decision
 * 220), an echo of 127.0.0.1 is answered. In a child, because the drop is
 * for good. */
func TestEchoesAsTheNetModuleRuns(t *testing.T) {
	if os.Getenv("NETPROBE_CHILD") == "1" {
		if err := dropToNetAdmin(); err != nil {
			os.Stdout.WriteString("DROP " + err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := ICMP{}.Ping(ctx, "127.0.0.1")
		switch {
		case err == nil:
			os.Stdout.WriteString("ANSWERED")
		case errors.Is(err, ErrUnavailable):
			os.Stdout.WriteString("UNAVAILABLE " + err.Error())
		default:
			os.Stdout.WriteString("OTHER " + err.Error())
		}
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root, as the net module runs")
	}
	b, err := os.ReadFile("/proc/sys/net/ipv4/ping_group_range")
	if err != nil {
		t.Skip(err)
	}
	f := strings.Fields(string(b))
	rootMay := false
	if len(f) == 2 {
		lo, err1 := strconv.Atoi(f[0])
		hi, err2 := strconv.Atoi(f[1])
		rootMay = err1 == nil && err2 == nil && lo <= 0 && 0 <= hi
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestEchoesAsTheNetModuleRuns")
	cmd.Env = append(os.Environ(), "NETPROBE_CHILD=1")
	out, _ := cmd.Output()
	got := string(out)
	if i := strings.Index(got, "ANSWERED"); i >= 0 {
		got = "ANSWERED"
	} else if i := strings.Index(got, "UNAVAILABLE"); i >= 0 {
		got = got[i:]
	}
	if rootMay {
		if got != "ANSWERED" {
			t.Errorf("ping_group_range %q has root's group, and: %s", f, got)
		}
		return
	}
	if !strings.HasPrefix(got, "UNAVAILABLE") || !strings.Contains(got, "net.ipv4.ping_group_range leaves out group 0") ||
		!strings.Contains(got, "CAP_NET_RAW") {
		t.Errorf("ping_group_range %q, without CAP_NET_RAW: %s", f, got)
	}
}
