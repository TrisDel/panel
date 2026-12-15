package server

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

/* What a compromised web tier could leave in the spool instead of an upload
 * (review, 1.94.0): each is refused, and none of them blocks. */
func TestTheSpoolIsReadOnlyAsAPlainFile(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	os.WriteFile(secret, []byte("root's"), 0o600)

	good := filepath.Join(dir, "good")
	os.WriteFile(good, []byte("upload"), 0o640)
	f, err := openSpool(good, -1)
	if err != nil {
		t.Fatalf("a plain upload: %v", err)
	}
	f.Close()

	link := filepath.Join(dir, "link")
	os.Symlink(secret, link)
	hard := filepath.Join(dir, "hard")
	os.Link(secret, hard)
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)

	for name, want := range map[string]string{
		link: "a link", hard: "another name", fifo: "not a plain file", sub: "not a plain file",
	} {
		done := make(chan error, 1)
		go func() {
			f, err := openSpool(name, -1)
			if f != nil {
				f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %q", filepath.Base(name), err, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: opening it blocked", filepath.Base(name))
		}
	}

	if _, err := openSpool(filepath.Join(dir, "absent"), -1); !os.IsNotExist(err) {
		t.Errorf("an absent upload: %v", err)
	}
	if os.Getuid() == 0 {
		os.Chown(good, 4242, 4242)
		if _, err := openSpool(good, 4243); err == nil || !strings.Contains(err.Error(), "uid 4242") {
			t.Errorf("someone else's file: %v", err)
		}
		if f, err := openSpool(good, 4242); err != nil {
			t.Errorf("the uploader's own file: %v", err)
		} else {
			f.Close()
		}
	}
}

func mkfifo(p string) error { return syscall.Mkfifo(p, 0o600) }
