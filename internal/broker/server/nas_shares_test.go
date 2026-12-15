package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/nas"
	"panel/internal/secret"
)

// sharesFixture: films (btrfs) and stick (exFAT) mounted, old (btrfs) not.
func newSharesFixture(t *testing.T) *nasFixture {
	t.Helper()
	f := newNASFixture(t)
	mi := filepath.Join(f.roots.Proc, "self", "mountinfo")
	b, _ := os.ReadFile(mi)
	for i, d := range []struct{ name, fs string }{{"films", "btrfs"}, {"stick", "exfat"}, {"old", "btrfs"}} {
		os.WriteFile(filepath.Join(f.units, nas.UnitName(d.name)), []byte(nas.MountUnit(d.name, "/srv/"+d.name, fmt.Sprint("u", i), d.fs)), 0o644)
		if d.name != "old" {
			b = append(b, fmt.Sprintf("%d 20 8:%d / /srv/%s rw - %s /dev/sd%c1 rw\n", 40+i, 1+16*i, d.name, d.fs, 'e'+i)...)
		}
	}
	os.WriteFile(mi, b, 0o644)
	return f
}

func (f *nasFixture) logins(t *testing.T, accounts map[string]string) {
	t.Helper()
	var list []map[string]string
	for u, pw := range accounts {
		h := ""
		if pw != "" {
			h = secret.NTHash(pw)
		}
		list = append(list, map[string]string{"username": u, "nt_hash": h})
	}
	f.call(t, "nas.logins", map[string]any{"accounts": list})
}

func (f *nasFixture) file(name string) string {
	b, _ := os.ReadFile(name)
	return string(b)
}

func (f *nasFixture) systemctl() string {
	b, _ := os.ReadFile(f.sc)
	os.Remove(f.sc)
	return string(b)
}

func TestAFolderIsSharedWithTheAccountsChosen(t *testing.T) {
	f := newSharesFixture(t)
	// As the samba package leaves it: nmbd enabled, which the panel does not use.
	os.WriteFile(filepath.Join(f.root, "active-nmbd"), nil, 0o644)
	f.logins(t, map[string]string{"anna": "anna's password", "ben": "ben's password", "cleo": "", "eve": "eve's password"})
	got := f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films",
		"access": map[string]string{"anna": "write", "ben": "read", "cleo": "read", "eve": "read"}})
	if got["ok"] != true {
		t.Fatalf("share: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" || j.Action != "share" || j.Disk != "films" {
		t.Fatalf("the job: %+v", j)
	}
	if !strings.Contains(j.Steps[1].Detail, "nas-eve is there and the panel did not make it") {
		t.Errorf("eve's account is not said: %+v", j.Steps)
	}
	if s := f.ops.said(); s != "folder /srv/films/Films write" {
		t.Errorf("the installer was asked: %q", s)
	}
	conf := f.file(f.smb)
	for _, want := range []string{"[Films]\n   path = /srv/films/Films\n", "valid users = nas-anna nas-ben\n",
		"read list = nas-ben\n", "write list = nas-anna\n", "force user = panel-nas\n",
		"passdb backend = smbpasswd:" + filepath.Join(f.state, "smbpasswd")} {
		if !strings.Contains(conf, want) {
			t.Errorf("no %q in:\n%s", want, conf)
		}
	}
	// Eve's nas- account is somebody else's: not used. Cleo has no share password yet.
	if strings.Contains(conf, "nas-eve") || strings.Contains(conf, "nas-cleo") {
		t.Errorf("an account that cannot sign in is named:\n%s", conf)
	}
	pw := f.file(filepath.Join(f.etc, "passwd"))
	if !strings.Contains(pw, "nas-anna:x:") || !strings.Contains(pw, ":anna, the panel's shares:") ||
		!strings.Contains(pw, "nas-ben:x:") || strings.Contains(pw, "nas-cleo") ||
		!strings.Contains(pw, "nas-eve:x:1500:1500:Eve:") {
		t.Errorf("the accounts:\n%s", pw)
	}
	smbpw := f.file(filepath.Join(f.state, "smbpasswd"))
	if !strings.Contains(smbpw, "nas-anna:") || !strings.Contains(smbpw, ":"+secret.NTHash("anna's password")+":") ||
		strings.Contains(smbpw, "eve") {
		t.Errorf("the password file:\n%s", smbpw)
	}
	if fi, _ := os.Stat(filepath.Join(f.state, "smbpasswd")); fi.Mode().Perm() != 0o600 {
		t.Errorf("the password file is %v", fi.Mode())
	}
	if sc := f.systemctl(); !strings.Contains(sc, "enable --now smbd") || !strings.Contains(sc, "enable --now wsdd2.service") ||
		strings.Count(sc, "disable --now nmbd") != 1 {
		t.Errorf("systemctl:\n%s", sc)
	}
	st := f.call(t, "nas.state", map[string]any{})
	if s := fmt.Sprint(st["shares"]); !strings.Contains(s, "name:Films") || !strings.Contains(s, "disk:films") {
		t.Errorf("the state's shares: %s", s)
	}
	if a := fmt.Sprint(st["accounts"]); !strings.Contains(a, "name:cleo share_only:false share_password:false") ||
		!strings.Contains(a, "name:anna share_only:false share_password:true") {
		t.Errorf("the state's accounts: %s", a)
	}
	if ps := f.gate.hooks[NASModule].Ports(); len(ps) != 3 || ps[0].Port != "445" || ps[0].Scope != "local" {
		t.Errorf("ports: %+v", ps)
	}

	// Ben's password changes on a panel that does not know share passwords: no longer in.
	f.logins(t, map[string]string{"anna": "anna's password", "ben": "", "cleo": "", "eve": "eve's password"})
	if conf := f.file(f.smb); strings.Contains(conf, "nas-ben") {
		t.Errorf("ben is still in:\n%s", conf)
	}
	if pw := f.file(filepath.Join(f.etc, "passwd")); strings.Contains(pw, "nas-ben") {
		t.Errorf("nas-ben was left:\n%s", pw)
	}
	if sc := f.systemctl(); !strings.Contains(sc, "reload smbd") {
		t.Errorf("Samba was not told:\n%s", sc)
	}
	// Told the same again: nothing done.
	f.logins(t, map[string]string{"anna": "anna's password", "ben": "", "cleo": "", "eve": "eve's password"})
	if sc := f.systemctl(); sc != "" {
		t.Errorf("nothing changed, and yet:\n%s", sc)
	}

	// On exFAT: read only, whatever anna may do.
	f.call(t, "nas.share.set", map[string]any{"name": "Photos", "path": "/srv/stick/Photos",
		"access": map[string]string{"anna": "write"}})
	f.wait(t)
	conf = f.file(f.smb)
	if p := conf[strings.Index(conf, "[Photos]"):]; strings.Contains(p, "write list") || !strings.Contains(p, "read list = nas-anna") {
		t.Errorf("exFAT:\n%s", p)
	}

	// Not ejected while shared.
	if got := f.call(t, "nas.eject", map[string]any{"name": "films"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "share Films") {
		t.Errorf("ejected under a share: %v", got)
	}

	// Removed: the last one takes Samba down and the accounts with it.
	for _, n := range []string{"films", "Photos"} {
		if got := f.call(t, "nas.share.remove", map[string]any{"name": n}); got["ok"] != true || got["problem"] != "" {
			t.Errorf("remove %s: %v", n, got)
		}
	}
	if sc := f.systemctl(); !strings.Contains(sc, "disable --now smbd") || !strings.Contains(sc, "disable --now wsdd2.service") {
		t.Errorf("systemctl:\n%s", sc)
	}
	if pw := f.file(filepath.Join(f.etc, "passwd")); strings.Contains(pw, "nas-anna") || !strings.Contains(pw, "nas-eve") {
		t.Errorf("the accounts after:\n%s", pw)
	}
	if ps := f.gate.hooks[NASModule].Ports(); len(ps) != 0 {
		t.Errorf("ports with no share: %+v", ps)
	}
}

func TestAShareIsRefusedBeforeItsJob(t *testing.T) {
	f := newSharesFixture(t)
	f.logins(t, map[string]string{"anna": "anna's password"})
	f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films", "access": map[string]string{"anna": "read"}})
	f.wait(t)
	f.ops.mu.Lock()
	f.ops.calls = nil
	f.ops.mu.Unlock()
	v, _ := f.reg.Lookup("nas.share.set")
	for _, bad := range []string{`{"name":"IPC$","path":"/srv/films/x","access":{"anna":"read"}}`,
		`{"name":"X","path":"/srv/films/x"}`, `{"name":"X","path":"/srv/films/x\n","access":{"anna":"read"}}`} {
		if err := v.Validate([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for want, args := range map[string]map[string]any{
		"already called Films": {"name": "films", "path": "/srv/films/Other"},
		"already shared":       {"name": "Again", "path": "/srv/films/Films"},
		"not on a disk":        {"name": "Etc", "path": "/etc/x"},
		"not mounted":          {"name": "Old", "path": "/srv/old/x"},
		"no share called Nope": {"name": "New", "was": "Nope", "path": "/srv/films/New"},
	} {
		args["access"] = map[string]string{"anna": "read"}
		if got := f.call(t, "nas.share.set", args); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
			t.Errorf("%v: %v", args, got)
		}
	}
	// Renamed: the old name goes.
	f.call(t, "nas.share.set", map[string]any{"name": "Movies", "was": "Films", "path": "/srv/films/Films",
		"access": map[string]string{"anna": "write"}})
	f.wait(t)
	if conf := f.file(f.smb); strings.Contains(conf, "[Films]") || !strings.Contains(conf, "[Movies]") {
		t.Errorf("renamed:\n%s", conf)
	}
}

// Review, 1.116.0: who may sign in follows the accounts, at once and for good.
func TestShareAccessFollowsTheAccounts(t *testing.T) {
	f := newSharesFixture(t)
	f.logins(t, map[string]string{"anna": "anna's password", "ben": "ben's password"})
	// Only accounts there are.
	if got := f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films",
		"access": map[string]string{"anna": "write", "zoe": "read"}}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "no account called zoe") {
		t.Errorf("a share for nobody: %v", got)
	}
	f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films",
		"access": map[string]string{"anna": "write", "ben": "read"}})
	f.wait(t)
	sessions := func() string {
		b, _ := os.ReadFile(filepath.Join(f.root, "smbcontrol.log"))
		os.Remove(filepath.Join(f.root, "smbcontrol.log"))
		return string(b)
	}
	sessions()

	// Ben is deleted: out of the share, and what he has open is ended.
	f.logins(t, map[string]string{"anna": "anna's password"})
	if strings.Contains(f.file(f.smb), "nas-ben") || strings.Contains(fmt.Sprint(f.load(t)), "ben") {
		t.Errorf("ben is still in the share:\n%s", f.file(f.smb))
	}
	if got := sessions(); got != "4343 shutdown\n" {
		t.Errorf("sessions ended: %q", got)
	}
	// A new ben later is somebody else: no access he was not given.
	f.logins(t, map[string]string{"anna": "anna's password", "ben": "new ben's password"})
	if strings.Contains(f.file(f.smb), "nas-ben") {
		t.Errorf("the new ben has the old one's access:\n%s", f.file(f.smb))
	}
	// Anna's new password: her open connection ended, the old password no longer in.
	f.logins(t, map[string]string{"anna": "anna's new password", "ben": "new ben's password"})
	if got := sessions(); got != "4242 shutdown\n" {
		t.Errorf("sessions ended: %q", got)
	}
	// Disabled: said so on the page.
	f.call(t, "nas.logins", map[string]any{"accounts": []map[string]any{{"username": "anna", "nt_hash": ""},
		{"username": "ben", "nt_hash": "", "disabled": true}}})
	if a := fmt.Sprint(f.call(t, "nas.state", map[string]any{})["accounts"]); !strings.Contains(a, "disabled:true name:ben") {
		t.Errorf("the state's accounts: %s", a)
	}
}

// A share saved while NAS is off does not start Samba (review, 1.116.0).
func TestAShareSavedWithNASOffDoesNotStartSamba(t *testing.T) {
	f := newSharesFixture(t)
	f.logins(t, map[string]string{"anna": "anna's password"})
	f.systemctl()
	f.gate.set(context.Background(), proto.Actor{User: "x"}, NASModule, false)
	f.systemctl()
	f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films", "access": map[string]string{"anna": "write"}})
	if j := f.wait(t); j.State != "done" {
		t.Fatalf("the job: %+v", j)
	}
	if sc := f.systemctl(); strings.Contains(sc, "enable --now smbd") {
		t.Errorf("Samba started with NAS off:\n%s", sc)
	}
}

func (f *nasFixture) load(t *testing.T) []nas.Share {
	t.Helper()
	var st struct {
		Shares []nas.Share `json:"shares"`
	}
	b, _ := os.ReadFile(filepath.Join(f.state, "shares.json"))
	json.Unmarshal(b, &st)
	return st.Shares
}

// An account that could not be made is tried again at the next push, not only when something changes (review).
func TestWhatFailedIsTriedAgain(t *testing.T) {
	f := newSharesFixture(t)
	os.WriteFile(filepath.Join(f.root, "useradd-fails"), nil, 0o644)
	f.logins(t, map[string]string{"anna": "anna's password"})
	f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films", "access": map[string]string{"anna": "write"}})
	if j := f.wait(t); !strings.Contains(j.Steps[1].Detail, "making nas-anna") {
		t.Fatalf("the failure is not said: %+v", j.Steps)
	}
	os.Remove(filepath.Join(f.root, "useradd-fails"))
	f.logins(t, map[string]string{"anna": "anna's password"})
	if !strings.Contains(f.file(filepath.Join(f.etc, "passwd")), "nas-anna:") || !strings.Contains(f.file(f.smb), "valid users = nas-anna") {
		t.Errorf("not tried again:\n%s", f.file(f.smb))
	}
}

/* 1.116.1: a panel upgraded with NAS on has none of Samba's packages:
 * said on the page, and a share refused with what to do -- not "Unit
 * smbd.service does not exist" from a job. */
func TestSharesSayWhenSambaIsNotInstalled(t *testing.T) {
	f := newSharesFixture(t)
	st, _ := os.ReadFile(filepath.Join(f.root, "status"))
	os.WriteFile(filepath.Join(f.root, "status"), []byte(strings.Replace(strings.Replace(string(st),
		"Package: samba\nStatus: install ok installed", "Package: samba\nStatus: deinstall ok config-files", 1),
		"Package: wsdd2\nStatus: install ok installed\n\n", "", 1)), 0o644)
	f.logins(t, map[string]string{"anna": "anna's password"})
	if m := fmt.Sprint(f.call(t, "nas.state", map[string]any{})["missing"]); m != "[samba wsdd2]" {
		t.Errorf("missing: %s", m)
	}
	got := f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films", "access": map[string]string{"anna": "write"}})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "shares need samba, wsdd2, which are not installed") {
		t.Errorf("shared without Samba: %v", got)
	}
	if s := f.ops.said(); s != "" {
		t.Errorf("the installer was asked: %s", s)
	}
}

/* Who is using the shares now (1.167.0, decision 288): Samba's sessions
 * as the panel's accounts; nobody when Samba has nothing to say. */
func TestWhoIsUsingTheSharesIsRead(t *testing.T) {
	f := newSharesFixture(t)
	// Samba not running: nobody, and nothing logged every half minute.
	if got := fmt.Sprint(f.call(t, "nas.sessions", map[string]any{})["sessions"]); got != "[]" || strings.Contains(f.logs.String(), "smbstatus") {
		t.Errorf("Samba saying nothing: %s %q", got, f.logs.String())
	}
	os.WriteFile(filepath.Join(f.root, "smbstatus.json"), []byte(`{"sessions": {"1": {"username": "nas-anna", "remote_machine": "192.168.1.5"}},
	 "tcons": {"a": {"service": "Films", "session_id": "1", "connected_at": "2026-10-09T07:30:00+00:00"}}}`), 0o644)
	got := fmt.Sprint(f.call(t, "nas.sessions", map[string]any{})["sessions"])
	if !strings.Contains(got, "user:anna") || !strings.Contains(got, "machine:192.168.1.5") || !strings.Contains(got, "shares:[Films]") {
		t.Errorf("sessions: %s", got)
	}
	os.WriteFile(filepath.Join(f.root, "smbstatus.json"), []byte("not json"), 0o644)
	if got := fmt.Sprint(f.call(t, "nas.sessions", map[string]any{})["sessions"]); got != "[]" || !strings.Contains(f.logs.String(), "nas: smbstatus:") {
		t.Errorf("what is not JSON: %s %q", got, f.logs.String())
	}
}
