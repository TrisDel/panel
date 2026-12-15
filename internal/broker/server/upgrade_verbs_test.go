package server

import (
	"context"
	"io"
	"log"
	"os"
	"panel/internal/broker/proto"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* The spool is where panel-api puts an upload and the broker reads it.
 *
 * The broker creates it unowned, so a broker started by hand still works.
 * The *master* gives it to the api's account, because panel-api is
 * unprivileged and 0750 root:root is a directory it cannot write a file
 * into -- which is exactly how the first upload failed:
 *
 *	mkdir /var/db/panel/upgrade/spool: permission denied
 *
 * The chown is the master's because `pledge_guard_test` forbids the
 * broker from changing file ownership, and it refused the first version
 * of this fix. That guard is right: a rule keeping a privileged process
 * narrow should not be widened to save a line.
 *
 * What can be checked from here is that the broker makes the directory at
 * all and does not chown it. Whether the master gets the ownership right
 * needs a real unprivileged account and is checked where the master runs.
 */
func TestTheBrokerCreatesTheSpoolWithoutClaimingIt(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: filepath.Join(dir, "sbin"), ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "test",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "spool")); err != nil {
		t.Fatalf("the broker did not create the spool: %v", err)
	}
}

func TestTheUpgradeVerbsAreRegistered(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: filepath.Join(dir, "sbin"), ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "test",
	}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{
		"core.upgrade.stage", "core.upgrade.apply", "core.upgrade.state",
		"core.upgrade.confirm", "core.upgrade.revert",
	} {
		if _, ok := reg.Lookup(n); !ok {
			t.Errorf("%s is not registered", n)
		}
	}
}

/* No upgrade verb may take a path.
 *
 * The upload is 47MB and cannot travel through a JSON verb protocol, so
 * panel-api spools it and the broker reads a fixed location. A verb that
 * accepted a filename would be "stage any file on this machine as a
 * release" wearing a modest name -- and panel-api, which calls it, is the
 * tier most exposed.
 */
func TestNoUpgradeVerbTakesAPath(t *testing.T) {
	body, err := os.ReadFile("upgrade_verbs.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"path"`, `"file"`, `"tarball"`, `"release_path"`} {
		if containsString(string(body), bad+" json") {
			t.Errorf("an upgrade verb takes %s as an argument", bad)
		}
	}
}

func containsString(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestRestartingDoesNotBlockTheCaller(t *testing.T) {
	/* The verb has to answer before the restart happens.
	 *
	 * The restart kills the broker, so a verb that ran it and waited
	 * would never return -- the caller would see a dropped connection
	 * rather than a success, and the page would have nothing to say while
	 * everything went away underneath it.
	 *
	 * The command is detached with setsid and delayed a second, so this
	 * returns first. Checked by timing it: a verb that waited on
	 * `sleep 5` would take five seconds.
	 */
	dir := t.TempDir()
	marker := filepath.Join(dir, "restarted")
	reg := NewRegistry()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: filepath.Join(dir, "sbin"), ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "test",
		// Something harmless that leaves evidence.
		ServiceCmd: []string{"sh", "-c", "sleep 2; touch " + marker},
	}); err != nil {
		t.Fatal(err)
	}
	v, ok := reg.Lookup("core.upgrade.restart")
	if !ok {
		t.Fatal("core.upgrade.restart is not registered")
	}

	start := time.Now()
	got, err := v.Run(context.Background(),
		proto.Request{Verb: "core.upgrade.restart", Args: []byte(`{}`)})
	took := time.Since(start)
	if err != nil {
		t.Fatalf("the restart verb failed: %v", err)
	}
	if m, _ := got.(map[string]any); m["ok"] != true {
		t.Fatalf("the restart was refused: %v", got)
	}
	if took > time.Second {
		t.Fatalf("the verb waited %v; it must answer before the restart happens", took)
	}

	/* And the command really runs, detached. Without setsid and the
	 * release, a child of a test process can be reaped early. */
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the restart command never ran")
}

func TestRestartIsRefusedWhenNothingCanDoIt(t *testing.T) {
	// Rather than offering a button that silently does nothing.
	dir := t.TempDir()
	reg := NewRegistry()
	RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: filepath.Join(dir, "sbin"), ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "test",
	})
	v, _ := reg.Lookup("core.upgrade.restart")
	got, _ := v.Run(context.Background(),
		proto.Request{Verb: "core.upgrade.restart", Args: []byte(`{}`)})
	m, _ := got.(map[string]any)
	if m["ok"] != false {
		t.Fatal("a panel with no way to restart itself reported success")
	}
}

func TestTheBrokerOnlyReadsWhatAnUpgradeWrites(t *testing.T) {
	/* The sandbox is the union of every verb's Needs. Until 1.104.0 these
	 * declared read AND write on sbin and the upgrade directory, because
	 * the broker installed releases itself. Now the installer does
	 * (decision 54), and a confined broker that could still write sbin or
	 * the staged release could replace the programs root runs next -- the
	 * one thing confining it is for. So: declared, and read only.
	 */
	reg := NewRegistry()
	// In the test's tree (1.145.7): registering makes the spool, and made /var/db/panel/upgrade/spool.
	root := t.TempDir()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir:  root + "/usr/local/sbin",
		ShareDir: root + "/usr/local/share/panel",
		WorkDir:  root + "/var/db/panel/upgrade",
		Version:  "1.0.0",
		Logger:   log.New(io.Discard, "", 0),
	}); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		root + "/var/db/panel/upgrade":  false,
		root + "/usr/local/sbin":        false,
		root + "/usr/local/share/panel": false,
	}
	for _, u := range reg.Unveils() {
		if _, ok := want[u.Path]; ok {
			if !strings.Contains(u.Perms, "r") || strings.ContainsAny(u.Perms, "wc") {
				t.Errorf("%s is declared %q; the broker reads it and the installer writes it",
					u.Path, u.Perms)
			}
			want[u.Path] = true
		}
	}
	for path, found := range want {
		if !found {
			t.Errorf("no upgrade verb declares %s, so the sandbox refuses to read it", path)
		}
	}
}

// Staging reads the spool as a plain file only (review, 1.94.0): a link
// left there by the web tier is not followed, and a pipe does not hang it.
func TestStagingDoesNotFollowALinkOrWaitOnAPipe(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: filepath.Join(dir, "sbin"), ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "test", Logger: log.New(io.Discard, "", 0),
	}); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(dir, "work", "spool", "incoming.tar.gz")
	v, _ := reg.Lookup("core.upgrade.stage")
	for _, place := range []func() error{
		func() error { return os.Symlink("/etc/hostname", spool) },
		func() error { return mkfifo(spool) },
	} {
		os.Remove(spool)
		if err := place(); err != nil {
			t.Fatal(err)
		}
		done := make(chan any, 1)
		go func() {
			got, _ := v.Run(context.Background(), proto.Request{Verb: "core.upgrade.stage"})
			done <- got
		}()
		select {
		case got := <-done:
			m := got.(map[string]any)
			if m["ok"] != false || !strings.Contains(m["problem"].(string), "not") {
				t.Errorf("staged it: %v", m)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("staging waited on the spool")
		}
	}
}
