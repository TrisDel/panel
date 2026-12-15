package server

import (
	"fmt"
	"io"
	"log"
	"strings"
	"testing"

	"panel/internal/nas"
)

/* Snapshots (1.191.0): the installer asked every minute and its answer
 * kept for the page, newest first; a folder of one listed, and something
 * restored from one as a job -- what is refused, refused before. */
func TestSnapshotsAreAskedForKeptAndRestoredFrom(t *testing.T) {
	f := newNASFixture(t)
	f.mounted("disk1")
	f.ops.answers = map[string]string{
		"snapshot": `{"disks":{"disk1":{"snaps":["@GMT-2026.10.16-00.00.00","@GMT-2026.10.17-12.00.00"],"paused":"the disk is nearly full"}}}`,
		"snapls":   `{"entries":[{"name":"a.txt","bytes":5,"mtime":"2026-10-17T11:00:00Z","now":"gone"}]}`,
		"restore":  "restored as it was, at Films/a.txt",
	}
	m := nasModuleOf(f)
	m.cfg.Installer, m.cfg.Gate, m.cfg.Logger = f.in, f.gate, log.New(io.Discard, "", 0)
	if _, ok := m.snapsOf("disk1"); ok {
		t.Fatal("known before asked")
	}
	m.snapOnce()
	st := m.snapState(nas.Mounted{Name: "disk1", FSType: "btrfs"})
	if fmt.Sprint(st["snaps"]) != "[@GMT-2026.10.17-12.00.00 @GMT-2026.10.16-00.00.00]" || st["paused"] != "the disk is nearly full" {
		t.Errorf("for the page: %v", st)
	}
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	m.registerSnapshots(f.reg)
	got := f.call(t, "nas.snapshots.browse", map[string]any{"name": "disk1", "snap": "@GMT-2026.10.17-12.00.00", "path": "Films"})
	if got["ok"] != true || !strings.Contains(fmt.Sprint(got["entries"]), "a.txt") {
		t.Errorf("browsed: %v", got)
	}
	for args, want := range map[string]map[string]any{
		"choose a file or a folder": {"name": "disk1", "snap": "@GMT-2026.10.17-12.00.00", "path": ""},
		"not a path within":         {"name": "disk1", "snap": "@GMT-2026.10.17-12.00.00", "path": "../etc"},
		"which snapshot":            {"name": "disk1", "snap": "yesterday", "path": "Films"},
		"keeps no snapshots":        {"name": "disk2", "snap": "@GMT-2026.10.17-12.00.00", "path": "Films"},
	} {
		f.refused(t, "nas.snapshots.restore", want, args)
	}
	got = f.call(t, "nas.snapshots.restore", map[string]any{"name": "disk1", "snap": "@GMT-2026.10.17-12.00.00", "path": "Films/a.txt"})
	if got["ok"] != true {
		t.Fatalf("restore: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" || j.Action != "restore" || j.Name != "a.txt" || j.Disk != "disk1" || !strings.Contains(j.Steps[0].Detail, "restored as it was") {
		t.Errorf("the job: %+v", j)
	}
	if !strings.Contains(f.ops.said(), "restore disk1 Films/a.txt @GMT-2026.10.17-12.00.00") {
		t.Errorf("asked:\n%s", f.ops.said())
	}
	// Asked again: the disk gone from the answer is gone from the page.
	f.ops.answers["snapshot"] = `{"disks":{}}`
	m.snapOnce()
	if _, ok := m.snapsOf("disk1"); ok {
		t.Error("kept a disk the installer no longer names")
	}
}

// A folder listed to choose one to share (1.215.0): the installer's answer, and what is refused first.
func TestAFolderIsBrowsedToShare(t *testing.T) {
	f := newNASFixture(t)
	f.mounted("disk1")
	f.ops.answers = map[string]string{"ls": `{"dirs":[{"name":"Films","folders":2,"files":1}],"files":[]}`}
	m := nasModuleOf(f)
	m.cfg.Installer, m.cfg.Gate, m.cfg.Logger = f.in, f.gate, log.New(io.Discard, "", 0)
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	m.registerSnapshots(f.reg)
	got := f.call(t, "nas.folders.browse", map[string]any{"name": "disk1", "path": "Media"})
	if got["ok"] != true || !strings.Contains(fmt.Sprint(got["dirs"]), "Films") {
		t.Errorf("browsed: %v", got)
	}
	if !strings.Contains(f.ops.said(), "ls disk1 Media") {
		t.Errorf("asked:\n%s", f.ops.said())
	}
	for want, args := range map[string]map[string]any{
		"not a path within": {"name": "disk1", "path": "../etc"},
		"hidden":            {"name": "disk1", "path": "Media/.git"},
		"own data":          {"name": "disk1", "path": "panel-apps"},
	} {
		f.refused(t, "nas.folders.browse", args, want)
	}
}
