package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/nas"
)

/* A folder listed to choose one to share (1.215.0): folders counted,
 * files greyed and capped, hidden names and the apps' data left out, a
 * link listed and never followed, nothing outside the disk. */
func TestAFolderIsListedToChooseAShare(t *testing.T) {
	b, at, _ := snapBench(t)
	ctx := context.Background()
	mk := func(p string) { os.MkdirAll(filepath.Join(at, p), 0o755) }
	put := func(p, s string) { os.WriteFile(filepath.Join(at, p), []byte(s), 0o644) }
	mk("Media/Films/Alien")
	mk("Media/Films/Brazil")
	put("Media/Films/list.txt", "x")
	mk("Media/Series")
	mk("Media/.thumbs")
	put("Media/README.txt", "hello")
	put("Media/.DS_Store", "x")
	os.Symlink("/etc", filepath.Join(at, "Media", "out"))
	mk(".snapshots/@GMT-2026.10.17-14.00.00")
	mk("panel-apps/jellyfin")
	for i := 0; i < nas.MaxFolderFiles+3; i++ {
		put(fmt.Sprintf("Media/Series/ep%02d.mkv", i), "e")
	}

	ls := func(p string) (nas.FolderList, error) {
		var got nas.FolderList
		out, err := b.l.Disk(ctx, DiskRequest{Op: "ls", Name: "disk1", Path: p}, nil)
		if err == nil {
			err = json.Unmarshal([]byte(out), &got)
		}
		return got, err
	}
	top, err := ls("")
	if err != nil || len(top.Dirs) != 1 || top.Dirs[0].Name != "Media" || len(top.Files) != 0 {
		t.Fatalf("the top: only Media, not the snapshots nor the apps' data: %+v %v", top, err)
	}
	if d := top.Dirs[0]; d.Folders != 2 || d.Files != 2 {
		t.Errorf("Media counted, hidden names left out: %+v", d)
	}
	media, _ := ls("Media")
	var words []string
	for _, d := range media.Dirs {
		words = append(words, fmt.Sprintf("%s/%d,%d", d.Name, d.Folders, d.Files))
	}
	for _, f := range media.Files {
		words = append(words, fmt.Sprintf("%s:%d:%v", f.Name, f.Bytes, f.Link))
	}
	if strings.Join(words, " ") != "Films/2,1 Series/0,53 README.txt:5:false out:0:true" {
		t.Errorf("Media: %s", strings.Join(words, " "))
	}
	series, _ := ls("Media/Series")
	if len(series.Files) != nas.MaxFolderFiles || series.MoreFiles != 3 {
		t.Errorf("files capped: %d and %d more", len(series.Files), series.MoreFiles)
	}
	for p, want := range map[string]string{
		"Media/out":        "not a folder",
		"Media/README.txt": "not a folder",
		"Media/Nothing":    "no folder",
		"../etc":           "not a path within",
		"Media/.thumbs":    "hidden",
		".snapshots":       "hidden",
		"panel-apps":       "apps keep their own data",
	} {
		if _, err := ls(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", p, err, want)
		}
	}
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "ls", Name: "disk9", Path: ""}, nil); err == nil || !strings.Contains(err.Error(), "not a disk the panel mounts") {
		t.Errorf("another disk: %v", err)
	}
	b.unmounted()
	if _, err := ls(""); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Errorf("unmounted: %v", err)
	}
}
