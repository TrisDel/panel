package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"panel/internal/apps"
)

/* Jellyfin and the graphics chip (1.126.0, the operator's answers): an
 * installed Jellyfin is given the chip when the machine has one -- its
 * unit rewritten once, a minute after the panel starts -- and Jellyfin's
 * hardware transcoding turned on, once (VA-API on the node), unless it had
 * one chosen already; from then on it is the operator's. Not for an app
 * with an update waiting, which gets the chip with the update. */
func TestJellyfinIsGivenTheGraphicsChip(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin,syncthing")
	var chip *apps.GPUDevice
	var m *appsModule
	var ops *appOps
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		c.FindGPU = func() *apps.GPUDevice { return chip }
		c.onModule = func(x *appsModule) { m = x }
		ops = o
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	// Syncthing too, which takes no chip.
	f.job(t, "apps.install", map[string]any{"id": "syncthing",
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}})
	if got := f.call(t, "apps.jellyfin.connect", map[string]any{"username": "admin", "password": "secret"}); got["ok"] != true {
		t.Fatalf("connect: %v", got)
	}
	unitPath := filepath.Join(f.unit, "panel-jellyfin.service")
	unit := func() string { b, _ := os.ReadFile(unitPath); return string(b) }
	if strings.Contains(unit(), "--device") || len(m.unitsBehind()) != 0 {
		t.Fatalf("a machine with no chip: %v\n%s", m.unitsBehind(), unit())
	}
	if f.jf.Encoding["HardwareAccelerationType"] != "none" {
		t.Errorf("hardware transcoding set with no chip: %v", f.jf.Encoding)
	}

	// The chip appears (or the panel is updated on a machine that has one).
	chip = &apps.GPUDevice{Path: "/dev/dri/renderD128", GID: 992}
	ops.mu.Lock()
	ops.gpu = chip
	ops.mu.Unlock()
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "jellyfin" {
		t.Fatalf("behind: %v", b)
	}
	m.followUnits()
	if !regexp.MustCompile(`--device /dev/dri/renderD128:/dev/dri/renderD128 --group-add 992 `).MatchString(unit()) ||
		!strings.Contains(unit(), "# panel-gpu: /dev/dri/renderD128 992\n") {
		t.Fatalf("the unit:\n%s", unit())
	}
	if j := f.wait(t); j.Action != "gpu" || j.State != "done" || j.By != "the panel" {
		t.Errorf("the job: %+v", j)
	}
	// Jellyfin's own setting, at its next look: on, the rest as it was.
	a := f.app(t, "jellyfin")
	e := f.jf.Encoding
	if e["HardwareAccelerationType"] != "vaapi" || e["VaapiDevice"] != "/dev/dri/renderD128" || e["EnableHardwareEncoding"] != true ||
		strings.Join(toStrings(e["HardwareDecodingCodecs"]), ",") != "h264,mpeg2video,vc1,vp8" || e["EncodingThreadCount"] != -1.0 {
		t.Errorf("Jellyfin's encoding: %v", e)
	}
	if st, _ := a["addon_state"].(map[string]any); st["gpu"] != "/dev/dri/renderD128" || st["hardware"] != "vaapi" {
		t.Errorf("the page is not told: %v", a)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "media", "jellyfin.json"))
	if !strings.Contains(string(b), `"hardware": "vaapi"`) {
		t.Errorf("what was done is not kept: %s", b)
	}
	// Once: switched off in Jellyfin, it stays off; nothing more to rewrite.
	f.jf.Mu.Lock()
	f.jf.Encoding["HardwareAccelerationType"] = "none"
	f.jf.Mu.Unlock()
	f.app(t, "jellyfin")
	if f.jf.Encoding["HardwareAccelerationType"] != "none" {
		t.Error("the operator's own choice was overruled")
	}
	before := ops.said()
	m.followUnits()
	if ops.said() != before {
		t.Errorf("rewritten again: %s", ops.said())
	}
	/* The node's group changes -- an update of the system gave "render"
	 * another number (1.189.2): rewritten, adding the new one. */
	chip = &apps.GPUDevice{Path: "/dev/dri/renderD128", GID: 993}
	ops.mu.Lock()
	ops.gpu = chip
	ops.mu.Unlock()
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "jellyfin" || b[0].action != "gpu" {
		t.Fatalf("behind, the group changed: %v", b)
	}
	m.followUnits()
	f.wait(t)
	if !strings.Contains(unit(), "--group-add 993 ") || !strings.Contains(unit(), "# panel-gpu: /dev/dri/renderD128 993\n") {
		t.Fatalf("the unit, the group changed:\n%s", unit())
	}
	// A unit from before 1.189.2, its marker without the group: rewritten once.
	os.WriteFile(unitPath, []byte(strings.Replace(unit(), "# panel-gpu: /dev/dri/renderD128 993\n", "# panel-gpu: /dev/dri/renderD128\n", 1)), 0o644)
	if b := m.unitsBehind(); len(b) != 1 {
		t.Fatalf("a unit from before, no group said: %v", b)
	}
	m.followUnits()
	f.wait(t)
	if b := m.unitsBehind(); len(b) != 0 {
		t.Errorf("still behind after it was rewritten: %v", b)
	}
	// An update waiting: left for the update.
	os.WriteFile(unitPath, []byte(strings.Replace(strings.Replace(unit(), "# panel-gpu: /dev/dri/renderD128 993\n", "", 1),
		apps.Jellyfin.Ref(), "docker.io/jellyfin/jellyfin@sha256:"+strings.Repeat("0", 64), 1)), 0o644)
	if b := m.unitsBehind(); len(b) != 0 {
		t.Errorf("an app with an update waiting would be updated unasked: %v", b)
	}
}

/* Jellyfin with hardware transcoding chosen already: left as it is. */
func TestJellyfinsOwnHardwareChoiceIsLeft(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		chip := &apps.GPUDevice{Path: "/dev/dri/renderD128", GID: 44}
		c.FindGPU = func() *apps.GPUDevice { return chip }
		o.gpu = chip
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.jf.Encoding["HardwareAccelerationType"] = "qsv"
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	f.call(t, "apps.jellyfin.connect", map[string]any{"username": "admin", "password": "secret"})
	if f.jf.Encoding["HardwareAccelerationType"] != "qsv" {
		t.Errorf("Jellyfin's own choice was replaced: %v", f.jf.Encoding)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "media", "jellyfin.json"))
	if !strings.Contains(string(b), `"hardware": "left"`) {
		t.Errorf("not kept as left: %s", b)
	}
}

func toStrings(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, s := range x {
			out = append(out, s.(string))
		}
	case []string:
		out = x
	}
	return out
}
