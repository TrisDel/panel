package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/nas"
)

/* A share another panel's NAS gave this one, mounted for the apps
 * (1.182.0; decisions 362-365): the verbs, cifs-utils installed when it is
 * missing, and the share offered beside the disks. The installer's own
 * part is tested in package installer. */

type shareOps struct {
	*appOps
	noCIFS bool
	disks  []string
	apt    []string
	fail   error
}

func (o *shareOps) Disk(ctx context.Context, r installer.DiskRequest, progress func(string)) (string, error) {
	o.disks = append(o.disks, r.Op+" "+r.Name+" "+r.Server+" "+r.Share+" "+r.User+" "+r.Password)
	if r.Op == "share" && o.noCIFS {
		return "", installer.ErrNoCIFS
	}
	if o.fail != nil {
		return "", o.fail
	}
	return "mounted", nil
}

func (o *shareOps) Apt(ctx context.Context, r installer.AptRequest, progress func(string)) (string, error) {
	o.apt = append(o.apt, r.Kind+" "+strings.Join(r.Packages, " "))
	o.noCIFS = false
	return "", nil
}

func TestASharedFolderIsMountedForTheApps(t *testing.T) {
	var so *shareOps
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		so = &shareOps{appOps: o, noCIFS: true}
		c.Installer.ops = so
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	args := map[string]any{"name": "nasfilms", "server": "10.0.1.5", "share": "Films", "user": "panel-media", "password": "pw-Secret1"}
	got := f.call(t, "apps.share.mount", args)
	if got["ok"] != true || got["at"] != "/srv/nasfilms" {
		t.Fatalf("%v", got)
	}
	// cifs-utils missing: installed, and asked again.
	if strings.Join(so.apt, ";") != "install cifs-utils" || len(so.disks) != 2 {
		t.Errorf("apt %v, disks %v", so.apt, so.disks)
	}
	// Refused by the installer: said.
	so.fail = os.ErrPermission
	if got := f.call(t, "apps.share.mount", args); got["ok"] != false || got["problem"] == "" {
		t.Errorf("refused: %v", got)
	}
	if got := f.call(t, "apps.share.unmount", map[string]any{"name": "nasfilms"}); got["ok"] != false {
		t.Errorf("refused, unmounting: %v", got)
	}
	so.fail = nil
	if got := f.call(t, "apps.share.unmount", map[string]any{"name": "nasfilms"}); got["ok"] != true || !strings.HasPrefix(so.disks[len(so.disks)-1], "unshare nasfilms") {
		t.Errorf("unmounting: %v %v", got, so.disks)
	}
	// The core's alone; the password not in the trail; checked first.
	v, _ := f.reg.Lookup("apps.share.mount")
	if !v.CoreOnly || !v.Sensitive || !strings.Contains(strings.Join(v.AlsoFor, ","), "core") {
		t.Errorf("the verb: %+v", v)
	}
	raw, _ := json.Marshal(args)
	if d := v.Detail(raw); strings.Contains(d, "pw-Secret1") || !strings.Contains(d, "//10.0.1.5/Films") {
		t.Errorf("its detail: %q", d)
	}
	bad, _ := json.Marshal(map[string]any{"name": "nasfilms", "server": "10.0.1.5", "share": "Films", "user": "panel-media", "password": "a\nb"})
	if v.Validate(bad) == nil {
		t.Error("a password on two lines")
	}
	u, _ := f.reg.Lookup("apps.share.unmount")
	if b, _ := json.Marshal(map[string]any{"name": "../etc"}); u.Validate(b) == nil {
		t.Error("unmounting a name that is not one")
	}
	if _, err := u.Run(context.Background(), proto.Request{}); err != nil {
		t.Error(err)
	}
}

// The share, mounted, is offered beside the disks, as itself.
func TestASharedFolderIsOfferedBesideTheDisks(t *testing.T) {
	var root string
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		root = filepath.Dir(c.StateDir)
		at := filepath.Join(root, "srv", "nasfilms")
		os.MkdirAll(at, 0o755)
		c.UnitDir = filepath.Join(root, "units")
		os.WriteFile(filepath.Join(c.UnitDir, "srv-nasfilms.mount"), []byte(nas.ShareUnit("nasfilms", at, "10.0.1.5", "Films", "/x", true)), 0o644)
		c.DiskProc = filepath.Join(root, "proc")
		os.MkdirAll(filepath.Join(c.DiskProc, "self"), 0o755)
		os.WriteFile(filepath.Join(c.DiskProc, "self", "mountinfo"), []byte("90 1 0:50 / "+at+" rw - cifs //10.0.1.5/Films rw\n"), 0o644)
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	b, _ := json.Marshal(f.call(t, "apps.catalogue", map[string]any{})["disks"])
	if !strings.Contains(string(b), `"device":"//10.0.1.5/Films","mount":"`+filepath.Join(root, "srv", "nasfilms")+`","server":"10.0.1.5","share":"Films","total":`) ||
		!strings.Contains(string(b), `"write":true}`) {
		t.Errorf("offered: %s", b)
	}
	// Not mounted now: not offered.
	os.WriteFile(filepath.Join(root, "proc", "self", "mountinfo"), nil, 0o644)
	if b, _ := json.Marshal(f.call(t, "apps.catalogue", map[string]any{})["disks"]); strings.Contains(string(b), "Films") {
		t.Errorf("offered unmounted: %s", b)
	}
}
