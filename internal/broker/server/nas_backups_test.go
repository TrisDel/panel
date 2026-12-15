package server

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nas"
)

/* Other panels' backups, kept here (1.183.0; decisions 366-369): written
 * root's alone into the panel's folder on a disk the panel mounts, the old
 * ones taken away, listed and read back; nowhere else. */
func TestAnotherPanelsBackupsAreKeptOnADisk(t *testing.T) {
	f := newNASFixture(t)
	at := filepath.Join(f.root, "disk1")
	os.MkdirAll(at, 0o755)
	os.WriteFile(filepath.Join(f.units, nas.UnitName("disk1")), []byte(nas.MountUnit("disk1", at, "uuid-disk1", "btrfs")), 0o644)
	mi := filepath.Join(f.roots.Proc, "self", "mountinfo")
	os.MkdirAll(filepath.Dir(mi), 0o755)
	was, _ := os.ReadFile(mi)
	os.WriteFile(mi, append(was, []byte("90 1 8:1 / "+at+" rw - btrfs /dev/sdb1 rw\n")...), 0o644)
	dir := nas.BackupFolder(at, "0123456789abcdef")
	put := func(name string, data []byte) map[string]any {
		return f.call(t, "nas.backups.put", map[string]any{"dir": dir, "name": name, "data": base64.StdEncoding.EncodeToString(data)})
	}
	if got := put("router-1.panelbackup", []byte("sealed one")); got["ok"] != true {
		t.Fatalf("kept: %v", got)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "router-1.panelbackup")); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v", fi)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("its folder: %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Dir(dir)); fi.Mode().Perm() != 0o700 {
		t.Errorf("the panels' folder: %v", fi.Mode())
	}
	// An old one, by the keeping rule, goes when the next is kept; yesterday's stays.
	yday := time.Now().Add(-26 * time.Hour)
	os.Chtimes(filepath.Join(dir, "router-1.panelbackup"), yday, yday)
	old := time.Now().Add(-60 * 24 * time.Hour)
	os.WriteFile(filepath.Join(dir, "router-0.panelbackup"), []byte("old"), 0o600)
	os.Chtimes(filepath.Join(dir, "router-0.panelbackup"), old, old)
	got := put("router-2.panelbackup", []byte("sealed two"))
	if b, _ := json.Marshal(got["removed"]); string(b) != `["router-0.panelbackup"]` {
		t.Errorf("removed: %s", b)
	}
	// Listed, newest first; read back.
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	os.Mkdir(filepath.Join(dir, "folder.panelbackup"), 0o700)
	l := f.call(t, "nas.backups.list", map[string]any{"dir": dir})
	if b, _ := json.Marshal(l["backups"]); !strings.Contains(string(b), `"name":"router-2.panelbackup","size":10},{`) || strings.Count(string(b), "name") != 2 ||
		strings.Index(string(b), "router-2") > strings.Index(string(b), "router-1") {
		t.Errorf("listed: %s", b)
	}
	g := f.call(t, "nas.backups.get", map[string]any{"dir": dir, "name": "router-1.panelbackup"})
	if d, _ := base64.StdEncoding.DecodeString(g["data"].(string)); string(d) != "sealed one" {
		t.Errorf("read back: %v", g)
	}
	if g := f.call(t, "nas.backups.get", map[string]any{"dir": dir, "name": "router-9.panelbackup"}); g["ok"] != false {
		t.Errorf("one not there: %v", g)
	}
	// Nowhere else, and nothing that is not one.
	v, _ := f.reg.Lookup("nas.backups.put")
	for what, a := range map[string]map[string]any{
		"a disk not mounted":   {"dir": nas.BackupFolder(filepath.Join(f.root, "disk2"), "0123456789abcdef"), "name": "x.panelbackup", "data": "eA=="},
		"another folder":       {"dir": filepath.Join(at, "Films"), "name": "x.panelbackup", "data": "eA=="},
		"a name with a folder": {"dir": dir, "name": "../x.panelbackup", "data": "eA=="},
	} {
		raw, _ := json.Marshal(a)
		if v.Validate(raw) == nil {
			t.Errorf("%s taken", what)
		}
	}
	for what, data := range map[string]string{"nothing": "", "not base64": "!!", "too big": base64.StdEncoding.EncodeToString(make([]byte, maxKeptBackup+1))} {
		if got := f.call(t, "nas.backups.put", map[string]any{"dir": dir, "name": "x.panelbackup", "data": data}); got["ok"] != false {
			t.Errorf("%s kept", what)
		}
	}
	for _, name := range []string{"nas.backups.put", "nas.backups.list", "nas.backups.get"} {
		v, _ := f.reg.Lookup(name)
		if !v.CoreOnly || strings.Join(v.AlsoFor, ",") != "core" {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// A disk with a unit, not mounted now, is not one to keep them on.
	at2 := filepath.Join(f.root, "disk2")
	os.MkdirAll(at2, 0o755)
	os.WriteFile(filepath.Join(f.units, nas.UnitName("disk2")), []byte(nas.MountUnit("disk2", at2, "uuid-disk2", "btrfs")), 0o644)
	raw2, _ := json.Marshal(map[string]any{"dir": nas.BackupFolder(at2, "0123456789abcdef")})
	if v, _ := f.reg.Lookup("nas.backups.list"); v.Validate(raw2) == nil {
		t.Error("on a disk not mounted")
	}
	// A disk that cannot be written to is not one to keep them on.
	os.WriteFile(filepath.Join(f.units, nas.UnitName("disk1")), []byte(nas.MountUnit("disk1", at, "uuid-disk1", "exfat")), 0o644)
	raw, _ := json.Marshal(map[string]any{"dir": dir})
	if v, _ := f.reg.Lookup("nas.backups.list"); v.Validate(raw) == nil {
		t.Error("on a disk that cannot be written to")
	}
	_ = proto.Request{}
}
