package nas_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "panel/internal/nas"
)

const anna = "8846F7EAEE8FB117AD06BDD830B7586C"

func TestSharesAreRenderedForSamba(t *testing.T) {
	shares := []Share{
		{Name: "Films", Path: "/srv/films/Films", Access: map[string]string{"anna": Write, "ben": Read, "cleo": Read}, Owner: "panel-nas"},
		{Name: "Old photos", Path: "/srv/stick/Photos", Comment: "from the camera", Access: map[string]string{"anna": Write}},
		{Name: "Nobody yet", Path: "/srv/films/x", Access: map[string]string{"cleo": Write}},
		{Name: "Whole", Path: "/srv/films", Access: map[string]string{"anna": Write}, Owner: "panel-nas"},
	}
	logins := []Login{{"anna", anna}, {"ben", strings.Repeat("A", 32)}, {"dan", "not a hash"}}
	uids := map[string]int{"anna": 990, "ben": 991, "dan": 992}
	f := Render(shares, logins, uids, map[string]bool{"Films": true, "Old photos": false, "Nobody yet": true, "Whole": true},
		map[string]string{"Films": "/srv/films", "Whole": "/srv/films", "Nobody yet": "/srv/films"}, "/var/db/panel/nas/usermap", "/var/db/panel/nas/smbpasswd")
	if f.Passwd != "nas-anna:990:"+strings.Repeat("X", 32)+":"+anna+":[UX         ]:LCT-60000000:\n"+
		"nas-ben:991:"+strings.Repeat("X", 32)+":"+strings.Repeat("A", 32)+":[UX         ]:LCT-60000000:\n" {
		t.Errorf("the password file:\n%s", f.Passwd)
	}
	if f.UserMap != "nas-anna = anna\nnas-ben = ben\n" {
		t.Errorf("the map:\n%s", f.UserMap)
	}
	for _, want := range []string{
		"[Films]\n   path = /srv/films/Films\n   browseable = yes\n   read only = yes\n   valid users = nas-anna nas-ben\n" +
			"   read list = nas-ben\n   write list = nas-anna\n   vfs objects = catia fruit streams_xattr shadow_copy2\n" +
			"   shadow:mountpoint = /srv/films\n   shadow:snapdir = /srv/films/.snapshots\n" +
			"   shadow:format = @GMT-%Y.%m.%d-%H.%M.%S\n   shadow:sort = desc\n   force user = panel-nas\n",
		// The whole disk shared: its snapshots' folder is not shown in it (1.191.0), nor the apps' data (1.215.0).
		"   shadow:sort = desc\n   veto files = /.snapshots/panel-apps/\n   force user = panel-nas\n",
		// exFAT: read, whatever anna may do.
		"[Old photos]\n   path = /srv/stick/Photos\n   comment = from the camera\n   browseable = yes\n   read only = yes\n" +
			"   valid users = nas-anna\n   read list = nas-anna\n",
		// cleo has no share password yet: not offered.
		"[Nobody yet]\n   path = /srv/films/x\n   browseable = yes\n   read only = yes\n   available = no\n",
		"map to guest = never", "passdb backend = smbpasswd:/var/db/panel/nas/smbpasswd",
	} {
		if !strings.Contains(f.Conf, want) {
			t.Errorf("no %q in:\n%s", want, f.Conf)
		}
	}
	old := f.Conf[strings.Index(f.Conf, "[Old photos]"):]
	old = old[:strings.Index(old, "\n\n")]
	if strings.Contains(old, "write list") || strings.Contains(old, "force user") {
		t.Errorf("a share on exFAT is written to:\n%s", old)
	}
	if strings.Count(f.Conf, "veto files") != 1 {
		t.Errorf("the snapshots' folder hidden in a share that is not the whole disk:\n%s", f.Conf)
	}
	if strings.Contains(f.Conf, "cleo") || strings.Contains(f.Conf, "dan") {
		t.Errorf("an account that cannot sign in is named:\n%s", f.Conf)
	}
	// Samba's own reading of it, where Samba is.
	if tp, err := exec.LookPath("testparm"); err == nil {
		p := filepath.Join(t.TempDir(), "smb.conf")
		os.WriteFile(p, []byte(f.Conf), 0o644)
		out, err := exec.Command(tp, "-s", "--debuglevel=1", p).CombinedOutput()
		if err != nil || strings.Contains(string(out), "Unknown parameter") || strings.Contains(string(out), "Ignoring unknown") {
			t.Errorf("testparm: %v\n%s", err, out)
		}
	}
}

func TestWhatASharesIsRefused(t *testing.T) {
	ok := Share{Name: "Films", Path: "/srv/films/Films", Access: map[string]string{"anna": Read}}
	if err := CheckShare(ok); err != nil {
		t.Fatal(err)
	}
	if err := CheckShare(Share{Name: "F", Path: "/srv/films/Family photos", Access: ok.Access}); err != nil {
		t.Errorf("a space inside a name: %v", err)
	}
	for name, s := range map[string]Share{
		"a reserved name":   {Name: "IPC$", Path: ok.Path, Access: ok.Access},
		"homes":             {Name: "Homes", Path: ok.Path, Access: ok.Access},
		"a bracket":         {Name: "Films]", Path: ok.Path, Access: ok.Access},
		"a newline in path": {Name: "F", Path: "/srv/a\n[global]", Access: ok.Access},
		"a relative path":   {Name: "F", Path: "srv/a", Access: ok.Access},
		"nobody":            {Name: "F", Path: ok.Path},
		"an odd access":     {Name: "F", Path: ok.Path, Access: map[string]string{"anna": "all"}},
		"a long name":       {Name: "F", Path: ok.Path, Access: map[string]string{strings.Repeat("a", 29): Read}},
		"a comment line":    {Name: "F", Path: ok.Path, Comment: "x\n[global]", Access: ok.Access},
		// Samba drops a value's trailing spaces: this would share all of /srv/films (review).
		"a space at the end":     {Name: "F", Path: "/srv/films/ ", Access: ok.Access},
		"a part ending in space": {Name: "F", Path: "/srv/films/panel-apps /x", Access: ok.Access},
		"a part starting so":     {Name: "F", Path: "/srv/films/ x", Access: ok.Access},
		"a tab":                  {Name: "F", Path: "/srv/films/a\tb", Access: ok.Access},
	} {
		if CheckShare(s) == nil {
			t.Errorf("%s was not refused", name)
		}
	}
}

/* A whole disk without snapshots (ext4) or written to by nobody (exFAT)
 * hides the apps' data all the same (1.215.0). */
func TestAWholeDiskShareHidesThePanelsOwnFolders(t *testing.T) {
	shares := []Share{
		{Name: "Ext", Path: "/srv/ext", Access: map[string]string{"anna": Write}, Owner: "panel-nas"},
		{Name: "Stick", Path: "/srv/stick", Access: map[string]string{"anna": Read}},
		{Name: "Deep", Path: "/srv/ext/Media", Access: map[string]string{"anna": Read}},
	}
	f := Render(shares, []Login{{"anna", anna}}, map[string]int{"anna": 990},
		map[string]bool{"Ext": true, "Stick": false, "Deep": true}, map[string]string{}, "/m", "/p")
	for _, name := range []string{"Ext", "Stick"} {
		sec := f.Conf[strings.Index(f.Conf, "["+name+"]"):]
		if i := strings.Index(sec, "\n\n"); i > 0 {
			sec = sec[:i]
		}
		if !strings.Contains(sec, "veto files = /.snapshots/panel-apps/") {
			t.Errorf("%s:\n%s", name, sec)
		}
	}
	if strings.Count(f.Conf, "veto files") != 2 {
		t.Errorf("a folder on a disk hides nothing:\n%s", f.Conf)
	}
}
