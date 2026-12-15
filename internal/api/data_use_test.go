package api

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

/* Data use per device per month (1.206.0): the first reading only a
 * start; an address's bytes since its last count added to its device's
 * day; an IPv6 address's to the same device; the counters starting again
 * counted from nothing, not as a drop; and /api/device-data's month, and
 * a device's twelve. */
func TestDataUseIsCountedPerDevicePerMonth(t *testing.T) {
	srv, _, admin, _, _ := homeFixture(t)
	root := t.TempDir()
	sock := filepath.Join(root, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"),
		[]byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	var mu sync.Mutex
	body := ""
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/clients" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		io.WriteString(w, body)
	})}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	if probs := srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	srv.cfg.Modules.Recheck()
	reading := func(since int64, phoneV4, phoneV6, pc [2]uint64) {
		mu.Lock()
		body = fmt.Sprintf(`{"counted_since":%d,"clients":[
			{"mac":"AA:00:00:00:00:01","addresses":[
				{"addr":"192.168.50.2","family":"inet","bytes_in":%d,"bytes_out":%d},
				{"addr":"fd00::2","family":"inet6","bytes_in":%d,"bytes_out":%d}]},
			{"mac":"aa:00:00:00:00:02","addresses":[{"addr":"192.168.50.3","family":"inet","bytes_in":%d,"bytes_out":%d}]},
			{"mac":"aa:00:00:00:00:03","addresses":[{"addr":"192.168.50.4","family":"inet"}]}]}`,
			since, phoneV4[0], phoneV4[1], phoneV6[0], phoneV6[1], pc[0], pc[1])
		mu.Unlock()
		srv.sampleDevicePresence(context.Background())
	}
	month := func() map[string]any {
		_, got := admin.do("GET", "/api/device-data", "")
		d, _ := got["devices"].(map[string]any)
		return d
	}
	use := func(d map[string]any, mac string) string {
		x, _ := d[mac].(map[string]any)
		if x == nil {
			return "none"
		}
		return fmt.Sprint(x["down"], "/", x["up"])
	}
	admin.signIn("admin1", "admin pass 1")

	reading(1000, [2]uint64{5000, 500}, [2]uint64{100, 10}, [2]uint64{70, 7})
	if d := month(); len(d) != 0 {
		t.Errorf("the first reading counted: %v", d)
	}
	reading(1000, [2]uint64{8000, 800}, [2]uint64{300, 30}, [2]uint64{70, 7})
	d := month()
	if use(d, "aa:00:00:00:00:01") != "3200/320" || use(d, "aa:00:00:00:00:02") != "none" {
		t.Errorf("after a reading: %v", d)
	}
	// The table put in again -- a new device's address, a reboot: from nothing.
	reading(2000, [2]uint64{50, 5}, [2]uint64{0, 0}, [2]uint64{1000, 100})
	d = month()
	if use(d, "aa:00:00:00:00:01") != "3250/325" || use(d, "aa:00:00:00:00:02") != "1000/100" {
		t.Errorf("after the counters started again: %v", d)
	}
	_, got := admin.do("GET", "/api/device-data/AA:00:00:00:00:01", "")
	months, _ := got["months"].([]any)
	if len(months) != 12 {
		t.Fatalf("twelve months: %v", got)
	}
	last := months[11].(map[string]any)
	if last["month"] != time.Now().Format("2006-01") || fmt.Sprint(last["down"]) != "3250" || fmt.Sprint(months[0].(map[string]any)["down"]) != "0" {
		t.Errorf("the device's months: %v", months)
	}
	if got["counting_since"] != time.Now().Format("2006-01-02") {
		t.Errorf("counting since: %v", got["counting_since"])
	}
}
