package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

/* The fake system: passwd, group and shadow in a directory, and useradd,
 * usermod, groupadd, gpasswd and chpasswd played by this test binary
 * (TestFakeAccountTool) behind one-line wrapper scripts. So the verbs run
 * their real code -- reading the files, choosing what to run -- against a
 * machine nobody minds. */

func TestFakeAccountTool(t *testing.T) {
	root := os.Getenv("PANEL_FAKE_ACCOUNTS")
	if root == "" {
		t.Skip("run as a tool by the tests below")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if err := fakeTool(root, args[0], args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logCall(root, args)
	os.Exit(0)
}

func logCall(root string, args []string) {
	f, _ := os.OpenFile(filepath.Join(root, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
}

func fileLines(path string) []string {
	b, _ := os.ReadFile(path)
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func writeLines(path string, lines []string) {
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func editField(path, name string, field int, fn func(string) string) {
	lines := fileLines(path)
	for i, l := range lines {
		f := strings.Split(l, ":")
		if f[0] == name {
			f[field] = fn(f[field])
			lines[i] = strings.Join(f, ":")
		}
	}
	writeLines(path, lines)
}

func fakeTool(root, tool string, args []string) error {
	passwd, group, shadow := filepath.Join(root, "passwd"), filepath.Join(root, "group"), filepath.Join(root, "shadow")
	addMember := func(grp, user string) {
		editField(group, grp, 3, func(m string) string {
			if m == "" {
				return user
			}
			return m + "," + user
		})
	}
	switch tool {
	case "groupadd":
		name := args[len(args)-1]
		lines := fileLines(group)
		writeLines(group, append(lines, name+":x:"+strconv.Itoa(900+len(lines))+":"))
	case "useradd":
		name := args[len(args)-1]
		var groups string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-G" {
				groups = args[i+1]
			}
		}
		uid := 1000 + len(fileLines(passwd))
		writeLines(passwd, append(fileLines(passwd),
			fmt.Sprintf("%s:x:%d:%d::/home/%s:/bin/bash", name, uid, uid, name)))
		writeLines(shadow, append(fileLines(shadow), name+":!:20000:0:99999:7:::"))
		for _, g := range strings.Split(groups, ",") {
			if g != "" {
				addMember(g, name)
			}
		}
	case "usermod":
		name := args[len(args)-1]
		for i := 0; i < len(args)-1; i++ {
			switch args[i] {
			case "-e":
				v := args[i+1]
				editField(shadow, name, 7, func(string) string { return v })
			case "-p":
				v := args[i+1]
				editField(shadow, name, 1, func(string) string { return v })
			case "-G":
				addMember(args[i+1], name)
			}
		}
	case "gpasswd": // -d user group
		user, grp := args[1], args[2]
		editField(group, grp, 3, func(m string) string {
			var keep []string
			for _, x := range strings.Split(m, ",") {
				if x != user && x != "" {
					keep = append(keep, x)
				}
			}
			return strings.Join(keep, ",")
		})
	case "chpasswd":
		b, _ := io.ReadAll(os.Stdin)
		line := strings.TrimRight(string(b), "\n")
		name, pw, _ := strings.Cut(line, ":")
		os.WriteFile(filepath.Join(root, "chpasswd-"+name), []byte(pw), 0o600)
		editField(shadow, name, 1, func(string) string { return "$y$fake" })
	case "sshd": // -t, or -T -C user=...
		if args[0] == "-T" {
			if b, err := os.ReadFile(filepath.Join(root, "sshd-T")); err == nil {
				os.Stdout.Write(b)
			}
			return nil
		}
		if _, err := os.Stat(filepath.Join(root, "sshd-refuses")); err == nil {
			return fmt.Errorf("bad configuration option")
		}
	case "loginctl":
	case "reload":
	default:
		return fmt.Errorf("unknown tool %s", tool)
	}
	return nil
}

type sshFixture struct {
	root string
	reg  *Registry
	cfg  SSHAccountsConfig
}

func newSSHFixture(t *testing.T) *sshFixture {
	t.Helper()
	root := t.TempDir()
	writeLines(filepath.Join(root, "passwd"), []string{
		"root:x:0:0:root:/root:/bin/bash",
		"backup:x:34:34:backup:/var/backups:/usr/sbin/nologin",
		"robin:x:1000:1000:Robin:/home/robin:/bin/bash", // made by hand
		"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin",
		"svc:x:64055:64055:a daemon with a shell:/var/lib/svc:/bin/sh", // Debian's reserved range
		"leaver:x:1001:1001:Gone:/home/leaver:/bin/bash",               // expired on purpose
	})
	writeLines(filepath.Join(root, "group"), []string{
		"root:x:0:", "sudo:x:27:robin", "robin:x:1000:",
	})
	writeLines(filepath.Join(root, "shadow"), []string{
		"root:!:20000:0:99999:7:::", "backup:*:20000:0:99999:7:::",
		"robin:$y$byhand:20000:0:99999:7:::",
		"nobody:*:20000:0:99999:7:::", "svc:*:20000:0:99999:7:::", "leaver:$y$old:20000:0:99999:7::1:",
	})
	os.WriteFile(filepath.Join(root, "login.defs"), []byte("UID_MIN 1000\nUID_MAX 60000\n"), 0o644)
	// What sshd -T says once the drop-in is in effect.
	os.WriteFile(filepath.Join(root, "sshd-T"), []byte("passwordauthentication no\n"+
		"kbdinteractiveauthentication no\nauthorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2 "+
		filepath.Join(root, "panel_keys")+"/%u\n"), 0o644)
	tool := func(name string) string {
		p := filepath.Join(root, "bin", name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("#!/bin/sh\nPANEL_FAKE_ACCOUNTS='"+root+"' exec '"+os.Args[0]+
			"' -test.run='^TestFakeAccountTool$' -- "+name+" \"$@\"\n"), 0o755)
		return p
	}
	os.MkdirAll(filepath.Join(root, "sshd_config.d"), 0o755)
	cfg := SSHAccountsConfig{
		StateDir: filepath.Join(root, "state"), KeysDir: filepath.Join(root, "panel_keys"),
		DropIn:     filepath.Join(root, "sshd_config.d", "10-panel-accounts.conf"),
		PasswdPath: filepath.Join(root, "passwd"), GroupPath: filepath.Join(root, "group"),
		ShadowPath: filepath.Join(root, "shadow"),
		Useradd:    tool("useradd"), Usermod: tool("usermod"), Groupadd: tool("groupadd"),
		Gpasswd: tool("gpasswd"), Chpasswd: tool("chpasswd"), Sshd: tool("sshd"),
		SudoBin: tool("sudo-present"), Loginctl: tool("loginctl"),
		LoginDefs: filepath.Join(root, "login.defs"),
		Reload:    [][]string{{tool("reload")}},
		Logger:    log.New(io.Discard, "", 0),
	}
	reg := NewRegistry()
	RegisterSSHAccountVerbs(reg, cfg)
	cfg.defaults()
	return &sshFixture{root: root, reg: reg, cfg: cfg}
}

func (f *sshFixture) call(t *testing.T, verb string, args any) map[string]any {
	t.Helper()
	v, ok := f.reg.Lookup(verb)
	if !ok {
		t.Fatalf("%s is not registered", verb)
	}
	raw, _ := json.Marshal(args)
	got, err := v.Run(context.Background(), proto.Request{Verb: verb, Args: raw,
		Actor: proto.Actor{User: "robin"}})
	if err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	b, _ := json.Marshal(got)
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func (f *sshFixture) reconcile(t *testing.T, w ...Wanted) map[string]string {
	t.Helper()
	got := f.call(t, "core.ssh.reconcile", map[string]any{"accounts": w})
	out := map[string]string{}
	list, _ := got["accounts"].([]any)
	for _, o := range list {
		m := o.(map[string]any)
		out[m["username"].(string)] = m["state"].(string)
	}
	if p, _ := got["problem"].(string); p != "" {
		out["!machine"] = p
	}
	return out
}

func (f *sshFixture) acct(t *testing.T, name string) *linuxAccount {
	t.Helper()
	a := &sshAccounts{cfg: f.cfg}
	acct, err := a.lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestANewAdminGetsAKeyOnlyAccountWithSudo(t *testing.T) {
	f := newSSHFixture(t)
	got := f.reconcile(t, Wanted{Username: "alice", Display: "Alice: \"A\"", Admin: true, Enabled: true})
	if got["alice"] != "created" {
		t.Fatalf("alice: %v", got)
	}
	a := f.acct(t, "alice")
	if a == nil || !a.Groups["panel-ssh"] || !a.Groups["sudo"] {
		t.Fatalf("alice's account: %+v", a)
	}
	if a.PasswordSet {
		t.Error("a new account has a usable password before the panel set one")
	}
	body, err := os.ReadFile(f.cfg.DropIn)
	if err != nil {
		t.Fatal("no sshd drop-in was written")
	}
	for _, want := range []string{"AuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2 " + f.cfg.KeysDir + "/%u",
		"Match Group panel-ssh", "PasswordAuthentication no", "Match all"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the drop-in lacks %q:\n%s", want, body)
		}
	}
	// Nothing outside the Match: every other user's login stays as it was.
	if strings.Contains(string(body), "\nAuthorizedKeysFile") {
		t.Error("AuthorizedKeysFile is set globally, replacing the machine's own for every user")
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(f.root, "calls"))), "reload") {
		t.Error("sshd was not reloaded")
	}
	// A second run changes nothing.
	os.Remove(filepath.Join(f.root, "calls"))
	if got := f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true}); got["alice"] != "unchanged" {
		t.Errorf("a second reconcile: %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(f.root, "calls")); len(b) > 0 {
		t.Errorf("a reconcile with nothing to do ran: %s", b)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAnExistingAccountIsOnlyTakenOverWhenAsked(t *testing.T) {
	f := newSSHFixture(t)
	before := string(mustRead(t, filepath.Join(f.root, "shadow"))) + string(mustRead(t, filepath.Join(f.root, "group")))
	got := f.reconcile(t, Wanted{Username: "robin", Admin: true, Enabled: true})
	if got["robin"] != "takeover" {
		t.Fatalf("robin: %v", got)
	}
	after := string(mustRead(t, filepath.Join(f.root, "shadow"))) + string(mustRead(t, filepath.Join(f.root, "group")))
	if before != after {
		t.Fatal("an account the panel did not make was changed without being taken over")
	}
	// Nor its password, nor its keys.
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "robin", "password": "hunter22"}); got["changed"] != false {
		t.Errorf("the password of an account not taken over was set: %v", got)
	}
	if got := f.call(t, "core.ssh.keys", map[string]any{"username": "robin", "keys": []string{ed25519Line(t)}}); got["ok"] != false {
		t.Errorf("keys were written for an account not taken over: %v", got)
	}

	if got := f.call(t, "core.ssh.adopt", map[string]any{"username": "robin"}); got["ok"] != true {
		t.Fatalf("adopt: %v", got)
	}
	if got := f.reconcile(t, Wanted{Username: "robin", Admin: true, Enabled: true}); got["robin"] != "enabled" {
		t.Fatalf("after taking over: %v", got)
	}
	if !f.acct(t, "robin").Groups["panel-ssh"] {
		t.Error("the taken-over account is not key-only")
	}
}

func TestSystemAccountsAreNeverTouched(t *testing.T) {
	f := newSSHFixture(t)
	if got := f.reconcile(t, Wanted{Username: "backup", Admin: true, Enabled: true}); got["backup"] != "system" {
		t.Fatalf("backup: %v", got)
	}
	if got := f.call(t, "core.ssh.adopt", map[string]any{"username": "backup"}); got["ok"] != false {
		t.Fatalf("a system account was taken over: %v", got)
	}
	if strings.Contains(string(mustRead(t, filepath.Join(f.root, "group"))), "backup") {
		t.Error("the system account was put in a group")
	}
}

func TestDemotingLocksAndPromotingUnlocks(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})

	f.reconcile(t, Wanted{Username: "alice", Admin: false, Enabled: true})
	a := f.acct(t, "alice")
	if !a.Expired || a.Groups["sudo"] {
		t.Fatalf("a demoted admin can still log in or sudo: %+v", a)
	}
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: false})
	if a := f.acct(t, "alice"); !a.Expired {
		t.Fatal("a disabled admin's account is open")
	}
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if a := f.acct(t, "alice"); a.Expired || !a.Groups["sudo"] {
		t.Fatalf("an admin enabled again cannot log in: %+v", a)
	}
}

func TestADeletedAdminIsLockedAndLosesItsKeys(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if got := f.call(t, "core.ssh.keys", map[string]any{"username": "alice", "keys": []string{ed25519Line(t)}}); got["ok"] != true {
		t.Fatalf("keys: %v", got)
	}
	f.reconcile(t) // alice is no longer in the panel
	if a := f.acct(t, "alice"); a == nil || !a.Expired || a.Groups["sudo"] {
		t.Fatalf("a deleted admin's account: %+v", a)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.KeysDir, "alice")); err == nil {
		t.Error("a deleted admin's keys are still there")
	}
}

func TestThePasswordIsSetForSudoButNeverThePublishedOne(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "panel"}); got["ok"] != false {
		t.Errorf("the published password was copied: %v", got)
	}
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "a:b\nroot:x"}); got["ok"] != false {
		t.Errorf("a password with a newline reached chpasswd: %v", got)
	}
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "correct horse:1"}); got["changed"] != true {
		t.Fatalf("set: %v", got)
	}
	if pw := string(mustRead(t, filepath.Join(f.root, "chpasswd-alice"))); pw != "correct horse:1" {
		t.Errorf("chpasswd was given %q", pw)
	}
	if !f.acct(t, "alice").PasswordSet {
		t.Error("the Linux password is still unset")
	}
	// At sign-in, only when not yet set.
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "other", "only_if_unsynced": true}); got["changed"] != false {
		t.Errorf("a sign-in replaced a password already set: %v", got)
	}
}

func TestKeysAreCheckedAndKeptOutOfTheHome(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	good := ed25519Line(t)
	for _, bad := range []string{
		`command="rm -rf /" ` + good,
		"ssh-ed25519 not*base64",
		"ssh-rsa " + strings.Fields(good)[1], // an ed25519 key labelled rsa
		rsaLine(t, 1024),
		"ssh-dss AAAAB3NzaC1kc3MAAACBAP",
		good + "\n" + good,
	} {
		if got := f.call(t, "core.ssh.keys", map[string]any{"username": "alice", "keys": []string{bad}}); got["ok"] != false {
			t.Errorf("accepted %q: %v", bad, got)
		}
	}
	got := f.call(t, "core.ssh.keys", map[string]any{"username": "alice",
		"keys": []string{good + " alice@laptop", rsaLine(t, 2048), good}})
	if got["ok"] != true {
		t.Fatalf("good keys refused: %v", got)
	}
	keys := got["keys"].([]any)
	if len(keys) != 2 {
		t.Errorf("a duplicate key was kept: %v", keys)
	}
	path := filepath.Join(f.cfg.KeysDir, "alice")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("the key file is writable by others: %v", fi.Mode())
	}
	if !strings.Contains(string(mustRead(t, path)), "alice@laptop") {
		t.Error("the comment was lost")
	}
	// And the state shows them.
	st := f.call(t, "core.ssh.state", map[string]any{"usernames": []string{"alice", "robin", "nobody-here"}})
	acc := st["accounts"].(map[string]any)
	a := acc["alice"].(map[string]any)
	if a["managed"] != true || len(a["keys"].([]any)) != 2 || a["key_only"] != true {
		t.Errorf("alice's state: %v", a)
	}
	if acc["robin"].(map[string]any)["managed"] != false || acc["nobody-here"].(map[string]any)["linux"] != false {
		t.Errorf("state: %v", acc)
	}
}

func TestADropInSshdRefusesIsTakenOutAgain(t *testing.T) {
	f := newSSHFixture(t)
	os.WriteFile(filepath.Join(f.root, "sshd-refuses"), nil, 0o644)
	got := f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if !strings.Contains(got["!machine"], "taken out again") {
		t.Fatalf("no problem reported: %v", got)
	}
	if _, err := os.Stat(f.cfg.DropIn); err == nil {
		t.Error("a drop-in sshd refused was left in place, where it stops every SSH login")
	}
}

/* --- keys for the tests ------------------------------------------------ */

func sshString(b []byte) []byte {
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out, uint32(len(b)))
	copy(out[4:], b)
	return out
}

func ed25519Line(t *testing.T) string {
	pub := make([]byte, 32)
	rand.Read(pub)
	blob := append(sshString([]byte("ssh-ed25519")), sshString(pub)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}

func rsaLine(t *testing.T, bits int) string {
	n := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	n.Add(n, big.NewInt(12345))
	blob := append(sshString([]byte("ssh-rsa")), sshString(big.NewInt(65537).Bytes())...)
	blob = append(blob, sshString(n.Bytes())...)
	return "ssh-rsa " + base64.StdEncoding.EncodeToString(blob)
}

var _ = time.Now

/* --- the review's findings (1.93.0), each as a check ------------------- */

func TestNobodyAndExpiredAccountsAreNotTakenOver(t *testing.T) {
	f := newSSHFixture(t)
	if got := f.call(t, "core.ssh.adopt", map[string]any{"username": "nobody"}); got["ok"] != false {
		t.Errorf("nobody (65534) was taken over: %v", got)
	}
	if got := f.reconcile(t, Wanted{Username: "nobody", Admin: true, Enabled: true}); got["nobody"] != "system" {
		t.Errorf("nobody: %v", got)
	}
	// Above UID_MAX, with a shell: still not a person's account.
	if got := f.call(t, "core.ssh.adopt", map[string]any{"username": "svc"}); got["ok"] != false {
		t.Errorf("an account above UID_MAX was taken over: %v", got)
	}
	if got := f.call(t, "core.ssh.adopt", map[string]any{"username": "leaver"}); got["ok"] != false {
		t.Errorf("an account expired on purpose was taken over: %v", got)
	}
}

func TestAnAccountMadeAgainUnderTheSameNameIsNotTheSameAccount(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "deploy", Admin: true, Enabled: true})
	// Deleted outside the panel, and made again by somebody else.
	lines := fileLines(filepath.Join(f.root, "passwd"))
	for i, l := range lines {
		if strings.HasPrefix(l, "deploy:") {
			lines[i] = "deploy:x:1500:1500::/home/deploy:/bin/bash"
		}
	}
	writeLines(filepath.Join(f.root, "passwd"), lines)
	if got := f.call(t, "core.ssh.keys", map[string]any{"username": "deploy", "keys": []string{ed25519Line(t)}}); got["ok"] != false {
		t.Errorf("keys were written for a different account of the same name: %v", got)
	}
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "deploy", "password": "x y z 1"}); got["changed"] == true {
		t.Errorf("a password was set on a different account of the same name: %v", got)
	}
	if got := f.reconcile(t, Wanted{Username: "deploy", Admin: true, Enabled: true}); got["deploy"] != "takeover" {
		t.Errorf("the new account was treated as the panel's: %v", got)
	}
}

func TestRevokingEndsSessionsAndForgetsThePassword(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "old pass 1"})
	os.Remove(filepath.Join(f.root, "calls"))

	f.reconcile(t, Wanted{Username: "alice", Admin: false, Enabled: true})
	calls := string(mustRead(t, filepath.Join(f.root, "calls")))
	if !strings.Contains(calls, "loginctl terminate-user alice") {
		t.Errorf("open sessions were left running: %s", calls)
	}
	if f.acct(t, "alice").PasswordSet {
		t.Error("the demoted account kept its password")
	}
	// Promoted again: its password comes back only from the panel's.
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if f.acct(t, "alice").PasswordSet {
		t.Error("the old password came back with the promotion")
	}
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "new pass 1",
		"only_if_unsynced": true}); got["changed"] != true {
		t.Errorf("the next sign-in did not set it again: %v", got)
	}
}

func TestNoPasswordIsSetWhileSshdWouldAcceptOne(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	// sshd_config without the Include line: the drop-in is ignored.
	os.WriteFile(filepath.Join(f.root, "sshd-T"), []byte("passwordauthentication yes\n"), 0o644)
	got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "a pass 1"})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "would accept a password") {
		t.Fatalf("a password was set while sshd accepts passwords: %v", got)
	}
	if f.acct(t, "alice").PasswordSet {
		t.Error("the account has a password SSH would accept")
	}
}

func TestAnUnreadableRecordFailsClosed(t *testing.T) {
	f := newSSHFixture(t)
	f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true},
		Wanted{Username: "bob", Admin: true, Enabled: true})
	os.WriteFile(filepath.Join(f.cfg.StateDir, "managed.json"), []byte("{not json"), 0o600)
	// bob has just been removed from the panel.
	got := f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true})
	if got["!machine"] == "" {
		t.Error("an unreadable record was not reported")
	}
	if !f.acct(t, "bob").Expired {
		t.Error("with the record unreadable, a removed admin stayed open")
	}
	if f.acct(t, "alice").Expired {
		t.Error("an admin the panel still lists was locked")
	}
}

/* Once the broker is confined, the tools that rewrite the account files run
 * through systemd-run (1.106.0, decision 58): the same accounts result, the
 * password still goes on standard input, and nothing else is wrapped. */
func TestAccountToolsGoThroughSystemdOnceTheBrokerIsConfined(t *testing.T) {
	bin := t.TempDir()
	runs := filepath.Join(bin, "runs")
	flags := filepath.Join(bin, "flags")
	os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\n"+
		`echo "$*" >> `+shQuote(flags)+"\n"+
		`while [ "$1" != "--" ]; do shift; done; shift; echo "$1" >> `+shQuote(runs)+"\nexec \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)

	f := newSSHFixture(t)
	if got := f.reconcile(t, Wanted{Username: "alice", Admin: true, Enabled: true}); got["alice"] != "created" {
		t.Fatalf("alice: %v", got)
	}
	if got := f.call(t, "core.ssh.password", map[string]any{"username": "alice", "password": "correct horse:1"}); got["changed"] != true {
		t.Fatalf("set: %v", got)
	}
	if pw := string(mustRead(t, filepath.Join(f.root, "chpasswd-alice"))); pw != "correct horse:1" {
		t.Errorf("chpasswd was given %q", pw)
	}
	through := string(mustRead(t, runs))
	for _, tool := range []string{f.cfg.Useradd, f.cfg.Chpasswd} {
		if !strings.Contains(through, tool+"\n") {
			t.Errorf("%s did not go through systemd-run:\n%s", filepath.Base(tool), through)
		}
	}
	// Waited for, with output and standard input passed through.
	for _, line := range strings.Split(strings.TrimSpace(string(mustRead(t, flags))), "\n") {
		if !strings.Contains(line, "--wait") || !strings.Contains(line, "--pipe") {
			t.Errorf("run as: %s", line)
		}
	}
	if strings.Contains(through, f.cfg.Sshd) {
		t.Error("sshd's checks, which only read, went through systemd-run too")
	}
}
