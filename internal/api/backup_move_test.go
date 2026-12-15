package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker"
	bserver "panel/internal/broker/server"
)

/* A move to new hardware through both tiers (1.203.0, decision 413): the
 * operator's R5S backed up, restored on a new panel with other ports, and
 * undone -- the real broker verbs over the real socket, each panel with
 * its own files and database. What he'd told panel about his home goes
 * with it: names, people, schedules, the networks, priorities. */
func TestMovingAPanelTakesTheHouseholdWithIt(t *testing.T) {
	ctx := context.Background()
	machine := func(files map[string]string) (bserver.BackupConfig, string) {
		d := t.TempDir()
		for name, body := range files {
			p := filepath.Join(d, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(body), 0o600)
		}
		return bserver.BackupConfig{Version: "1.203.0", Host: filepath.Base(d), PanelConf: filepath.Join(d, "panel.conf"),
			FirewallDir: filepath.Join(d, "fw"), DHCPDir: filepath.Join(d, "dhcp"), RestoreDir: filepath.Join(d, "restore"),
			WGStateDir: filepath.Join(d, "wg"), SplitDir: filepath.Join(d, "split"),
			Logger: log.New(io.Discard, "", 0)}, d
	}
	brokerFor := func(cfg bserver.BackupConfig) *broker.Client {
		reg := bserver.NewRegistry()
		if err := bserver.RegisterBackupVerbs(reg, cfg); err != nil {
			t.Fatal(err)
		}
		dir, _ := os.MkdirTemp("", "brk")
		t.Cleanup(func() { os.RemoveAll(dir) })
		aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
		srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
			Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
			Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
		if err != nil {
			t.Fatal(err)
		}
		srv.Listen()
		go srv.Serve()
		t.Cleanup(func() { srv.Close() })
		c := broker.NewClient(filepath.Join(dir, "b.sock"), 10*time.Second)
		t.Cleanup(func() { c.Close() })
		return c
	}

	r5sCfg, r5sDir := machine(map[string]string{
		"panel.conf":               "lan_iface = lan1\nlan_addr = 192.168.10.1/24\nwan_iface = wan0\n",
		"fw/model.json":            `{"rules":[]}`,
		"dhcp/model.json":          `{"interface":"lan1","router":"192.168.10.1"}`,
		"fw/networks.json":         `[{"id":"isolated","on":true,"vlan":15}]`,
		"fw/shaping.json":          `{"enabled":true,"uploads_only":true}`,
		"dhcp/adblock-exempt.json": `[{"mac":"aa:bb:cc:00:00:50"}]`,
		"wg/model.json":            `{"peers":[{"name":"Robin's phone"}]}`,
		"split/split.json":         `{"addresses":["192.168.10.23"],"enabled":true}`,
	})
	r5s := mkTestPanelWith(t, func(c *Config) { c.Broker = brokerFor(r5sCfg) })
	mila, err := r5s.st.AddPerson(ctx, "Mila", "teal", "")
	if err != nil {
		t.Fatal(err)
	}
	r5s.st.SetDeviceOwner(ctx, "aa:bb:cc:00:00:23", mila.ID)
	r5s.st.SetDeviceLabel(ctx, "aa:bb:cc:00:00:23", "Mila's iPad", "tablet", "admin1", time.Now())
	r5s.st.HouseholdSet(ctx, "schedule.person.1", `{"school nights":"21:00"}`)

	// The backup, as Maintenance downloads it.
	req := httptest.NewRequest("POST", "/api/backup", strings.NewReader(`{"passphrase":"move it"}`))
	req.RemoteAddr = "192.168.1.20:5000"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(r5s.c.cookie)
	req.Header.Set("X-CSRF-Token", r5s.c.csrf)
	rec := httptest.NewRecorder()
	r5s.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.Len() == 0 {
		t.Fatalf("the backup: %d %s", rec.Code, rec.Body.String())
	}
	archive := base64.StdEncoding.EncodeToString(rec.Body.Bytes())

	// The FW2B: a new panel with a person and a name of its own, Router never on.
	fw2bCfg, fw2bDir := machine(map[string]string{"panel.conf": "# a new panel\n"})
	fw2b := mkTestPanelWith(t, func(c *Config) { c.Broker = brokerFor(fw2bCfg) })
	fw2b.st.AddPerson(ctx, "Someone", "blue", "")
	fw2b.st.SetDeviceLabel(ctx, "ff:ff:ff:00:00:01", "theirs", "", "admin1", time.Now())

	body := func(extra string) string {
		b, _ := json.Marshal(map[string]string{"archive": archive, "passphrase": "move it"})
		return strings.TrimSuffix(string(b), "}") + extra + "}"
	}
	code, out := fw2b.c.do("POST", "/api/backup/preview", body(""))
	if code != 200 || out["ok"] != true {
		t.Fatalf("the preview: %d %v", code, out)
	}
	kinds := map[string]map[string]any{}
	for _, d := range out["differences"].([]any) {
		m := d.(map[string]any)
		kinds[m["kind"].(string)] = m
	}
	if kinds["household"] == nil || !strings.Contains(kinds["household"]["detail"].(string), "device names, people") {
		t.Errorf("the preview doesn't say the household comes with it: %v", out["differences"])
	}
	// This machine's ports are whatever the test runs on; wan0 is none of them.
	if kinds["wan"] == nil || kinds["wan"]["needs_choice"] != true {
		t.Errorf("the internet port not asked: %v", out["differences"])
	}
	lanChoice := "lo"
	code, out = fw2b.c.do("POST", "/api/backup/restore", body(`,"lan_iface":"`+lanChoice+`","wan_iface":"auto"`))
	if code != 200 || out["ok"] != true {
		t.Fatalf("the restore: %d %v", code, out)
	}
	people, _ := fw2b.st.People(ctx)
	labels, _ := fw2b.st.DeviceLabels(ctx)
	sched, _ := fw2b.st.HouseholdGet(ctx, "schedule.person.1")
	if len(people) != 1 || people[0].Name != "Mila" || labels["aa:bb:cc:00:00:23"].Name != "Mila's iPad" || labels["ff:ff:ff:00:00:01"].Name != "" ||
		sched != `{"school nights":"21:00"}` {
		t.Errorf("the household on the new panel: %+v %+v %q", people, labels, sched)
	}
	got := func(dir, name string) string { b, _ := os.ReadFile(filepath.Join(dir, name)); return string(b) }
	for _, f := range []string{"fw/networks.json", "fw/shaping.json", "dhcp/adblock-exempt.json", "wg/model.json", "split/split.json"} {
		if got(fw2bDir, f) != got(r5sDir, f) {
			t.Errorf("%s: %q", f, got(fw2bDir, f))
		}
	}
	if conf := got(fw2bDir, "panel.conf"); !strings.Contains(conf, "lan_iface = "+lanChoice) || strings.Contains(conf, "wan_iface") {
		t.Errorf("panel.conf: %s", conf)
	}
	if !strings.Contains(got(fw2bDir, "dhcp/model.json"), `"interface":"`+lanChoice+`"`) {
		t.Errorf("the DHCP model: %s", got(fw2bDir, "dhcp/model.json"))
	}

	// Undone: the new panel as it was.
	code, out = fw2b.c.do("POST", "/api/backup/restore/undo", "{}")
	if code != 200 {
		t.Fatalf("the undo: %d %v", code, out)
	}
	people, _ = fw2b.st.People(ctx)
	labels, _ = fw2b.st.DeviceLabels(ctx)
	if len(people) != 1 || people[0].Name != "Someone" || labels["ff:ff:ff:00:00:01"].Name != "theirs" || labels["aa:bb:cc:00:00:23"].Name != "" {
		t.Errorf("not put back: %+v %+v", people, labels)
	}
	if got(fw2bDir, "fw/networks.json") != "" || got(fw2bDir, "panel.conf") != "# a new panel\n" {
		t.Error("the files not put back")
	}
}
