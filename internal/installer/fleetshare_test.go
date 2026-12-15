package installer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/apps"
	"panel/internal/nas"
)

/* A share from another panel's NAS, mounted for the apps (1.182.0;
 * decisions 362-365). The disk bench's systemctl "mounts" by writing the
 * mount table. */

func shareBench(t *testing.T) *diskBench {
	b := newDiskBench(t, "")
	b.l.cfg.Disks.CredDir = filepath.Join(b.root, "creds")
	b.l.cfg.Disks.MountCIFS = filepath.Join(b.root, "bin/mount.cifs")
	os.WriteFile(b.l.cfg.Disks.MountCIFS, []byte("#!/bin/sh\n"), 0o755)
	b.cfg = b.l.cfg.Disks
	return b
}

func TestAShareFromAnotherPanelIsMountedAndTakenAway(t *testing.T) {
	b := shareBench(t)
	ctx := context.Background()
	req := DiskRequest{Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "My Films", User: "panel-media", Password: "s3cret-Pass"}
	if _, err := b.l.Disk(ctx, req, nil); err != nil {
		t.Fatalf("mounting: %v", err)
	}
	u, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, "srv-nasfilms.mount"))
	cred := filepath.Join(b.cfg.CredDir, "nasfilms.cred")
	for _, want := range []string{"# panel-share: nasfilms\n", "What=//10.0.1.5/My Films\n", "Type=cifs\n", "credentials=" + cred + ",",
		",ro\n", "WantedBy=remote-fs.target", "After=network-online.target", "_netdev", "dir_mode=0755"} {
		if !strings.Contains(string(u), want) {
			t.Errorf("the unit has no %q:\n%s", want, u)
		}
	}
	if strings.Contains(string(u), "s3cret") {
		t.Error("the password is in the unit")
	}
	c, _ := os.ReadFile(cred)
	if string(c) != "username=panel-media\npassword=s3cret-Pass\n" {
		t.Errorf("the credentials: %q", c)
	}
	if fi, _ := os.Stat(cred); fi.Mode().Perm() != 0o600 {
		t.Errorf("the credentials are %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(b.cfg.CredDir); fi.Mode().Perm() != 0o700 {
		t.Errorf("their folder is %v", fi.Mode().Perm())
	}
	// Not taken for a disk; read back as a share.
	if len(nas.PanelMounts(b.cfg.UnitDir)) != 0 {
		t.Error("taken for a disk")
	}
	fs := nas.FleetShares(b.cfg.UnitDir)
	if len(fs) != 1 || fs[0].Server != "10.0.1.5" || fs[0].Share != "My Films" || fs[0].Write || fs[0].At != filepath.Join(b.root, "srv/nasfilms") {
		t.Errorf("read back: %+v", fs)
	}
	// The same again: the one there. Another at that name: not touched.
	if out, err := b.l.Disk(ctx, req, nil); err != nil || !strings.Contains(out, "already mounted") {
		t.Errorf("again: %q %v", out, err)
	}
	other := req
	other.Share = "Music"
	if _, err := b.l.Disk(ctx, other, nil); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Errorf("another over it: %v", err)
	}
	// An app keeps its library there: not taken away.
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "panel-jellyfin.service"),
		[]byte(apps.Marker+"\n# panel-app: jellyfin 12.1 img@sha256:x\n# panel-folder: media "+filepath.Join(b.root, "srv/nasfilms")+"\n"), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "unshare", Name: "nasfilms"}, nil); err == nil || !strings.Contains(err.Error(), "Jellyfin") {
		t.Errorf("taken from under an app: %v", err)
	}
	os.Remove(filepath.Join(b.cfg.UnitDir, "panel-jellyfin.service"))
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "unshare", Name: "nasfilms"}, nil); err != nil {
		t.Fatalf("taking it away: %v", err)
	}
	if fileExists(filepath.Join(b.cfg.UnitDir, "srv-nasfilms.mount")) || fileExists(cred) || len(nas.FleetShares(b.cfg.UnitDir)) != 0 {
		t.Error("something was left")
	}
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "unshare", Name: "nasfilms"}, nil); err == nil {
		t.Error("taken away twice")
	}
	// Read back only from the panel's own units, under their own names.
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "srv-wrong.mount"), []byte(nas.ShareUnit("other", "/srv/other", "10.0.1.5", "X", "/c", false)), 0o644)
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "srv-theirs.mount"), []byte("[Mount]\nWhat=//10.0.1.9/Theirs\nWhere=/srv/theirs\nType=cifs\n"), 0o644)
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "srv-Bad.mount"), []byte(nas.ShareUnit("Bad", "/srv/Bad", "10.0.1.5", "X", "/c", false)), 0o644)
	if fs := nas.FleetShares(b.cfg.UnitDir); len(fs) != 0 {
		t.Errorf("read from units not the panel's: %+v", fs)
	}
	// A disk is not taken away as a share.
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "srv-films.mount"), []byte(nas.MountUnit("films", "/srv/films", "1234-5678", "exfat")), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "unshare", Name: "films"}, nil); err == nil {
		t.Error("a disk taken away as a share")
	}
}

func TestAShareThatCannotBeMountedLeavesNothing(t *testing.T) {
	b := shareBench(t)
	ctx := context.Background()
	req := DiskRequest{Op: "share", Name: "nasmusic", Server: "nas.lan", Share: "Music", User: "panel-media", Password: "pw", Write: true}
	b.l.cfg.Disks.Systemctl = "true" // says yes, mounts nothing
	if _, err := b.l.Disk(ctx, req, nil); err == nil {
		t.Fatal("reported mounted")
	}
	if fileExists(filepath.Join(b.cfg.UnitDir, "srv-nasmusic.mount")) || fileExists(filepath.Join(b.cfg.CredDir, "nasmusic.cred")) {
		t.Error("something was left")
	}
	// Write: open to the apps' own accounts.
	b.l.cfg.Disks.Systemctl = b.cfg.Systemctl
	if _, err := b.l.Disk(ctx, req, nil); err != nil {
		t.Fatal(err)
	}
	u, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, "srv-nasmusic.mount"))
	if !strings.Contains(string(u), "dir_mode=0777,rw\n") || len(nas.FleetShares(b.cfg.UnitDir)) != 1 || !nas.FleetShares(b.cfg.UnitDir)[0].Write {
		t.Errorf("written: %s", u)
	}
	// Without cifs-utils: said so.
	os.Remove(b.cfg.MountCIFS)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "share", Name: "other", Server: "nas.lan", Share: "Music", User: "panel-media", Password: "pw"}, nil); err != ErrNoCIFS {
		t.Errorf("no cifs-utils: %v", err)
	}
	// Over files: no.
	os.WriteFile(b.cfg.MountCIFS, []byte("#!/bin/sh\n"), 0o755)
	os.MkdirAll(filepath.Join(b.root, "srv/full"), 0o755)
	os.WriteFile(filepath.Join(b.root, "srv/full/x"), nil, 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "share", Name: "full", Server: "nas.lan", Share: "Music", User: "panel-media", Password: "pw"}, nil); err == nil ||
		!strings.Contains(err.Error(), "has files") {
		t.Errorf("over files: %v", err)
	}
}

func TestAShareRequestIsCheckedFirst(t *testing.T) {
	ok := DiskRequest{Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films", User: "panel-media", Password: "pw"}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for what, r := range map[string]DiskRequest{
		"a bad name":              {Op: "share", Name: "Nas-Films", Server: "10.0.1.5", Share: "Films", User: "panel-media", Password: "pw"},
		"a server with a path":    {Op: "share", Name: "nasfilms", Server: "10.0.1.5/x", Share: "Films", User: "panel-media", Password: "pw"},
		"an IPv6 server":          {Op: "share", Name: "nasfilms", Server: "fe80::1", Share: "Films", User: "panel-media", Password: "pw"},
		"a share with a slash":    {Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films/..", User: "panel-media", Password: "pw"},
		"an account with a comma": {Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films", User: "panel,x", Password: "pw"},
		"a password on two lines": {Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films", User: "panel-media", Password: "pw\nusername=root"},
		"no password":             {Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films", User: "panel-media"},
		"a password too long":     {Op: "share", Name: "nasfilms", Server: "10.0.1.5", Share: "Films", User: "panel-media", Password: strings.Repeat("x", 129)},
	} {
		if r.Check() == nil {
			t.Errorf("%s was taken", what)
		}
	}
	if (DiskRequest{Op: "unshare", Name: "nasfilms"}).Check() != nil {
		t.Error("unshare refused")
	}
}
