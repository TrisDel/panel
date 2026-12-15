package api

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestStoreErrExplainsPermissionDenied(t *testing.T) {
	/* The message a real machine showed was "Could not fetch · open
	 * /var/db/panel/blocklists/x.conf.new: permission denied", which reads
	 * as a download problem. The download had worked.
	 */
	err := storeErr(&fs.PathError{Op: "open", Path: "/var/db/panel/blocklists/x", Err: fs.ErrPermission},
		"/var/db/panel/blocklists")
	msg := err.Error()
	if !strings.Contains(msg, "downloaded") {
		t.Errorf("it should say the download worked: %q", msg)
	}
	if !strings.Contains(msg, "/var/db/panel/blocklists") {
		t.Errorf("it should name the directory to fix: %q", msg)
	}
	if !strings.Contains(msg, "belong to") {
		t.Errorf("it should say what is wrong with it: %q", msg)
	}
}

func TestStoreErrPassesOtherFailuresThrough(t *testing.T) {
	// An error nobody anticipated should still say what it was rather than
	// being flattened into a generic message.
	err := storeErr(errors.New("something odd"), "/tmp")
	if !strings.Contains(err.Error(), "something odd") {
		t.Errorf("the original error was lost: %v", err)
	}
}
