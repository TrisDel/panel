package installer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"panel/internal/nas"
)

/* A folder on a disk listed, to choose one to share (1.215.0; nas/folders.go).
 * Only reads, so not held up by a job running meanwhile. Walked to without
 * following a link (walk), and a link in it listed as a link, never opened. */

// folderMount is the disk a request names, among those the panel mounts, mounted.
func folderMount(c DiskConfig, name string) (nas.Mounted, error) {
	for _, m := range nas.PanelMounts(c.UnitDir) {
		if m.Name == name {
			if !mountedAt(c, m.At) {
				return m, fmt.Errorf("the disk %s is not mounted", name)
			}
			return m, nil
		}
	}
	return nas.Mounted{}, fmt.Errorf("%s is not a disk the panel mounts", name)
}

func folderList(c DiskConfig, r DiskRequest) (string, error) {
	m, err := folderMount(c, r.Name)
	if err != nil {
		return "", err
	}
	dir, fi, err := walk(m.At, r.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("there is no folder %s on %s", r.Path, r.Name)
		}
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a folder", r.Path)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	out := nas.FolderList{Dirs: []nas.FolderDir{}, Files: []nas.FolderFile{}}
	for _, e := range entries { // ReadDir sorts by name
		n := e.Name()
		if !nas.Listed(n, r.Path == "") {
			continue
		}
		switch {
		case e.Type().IsDir():
			if len(out.Dirs) >= nas.MaxFolderDirs {
				out.MoreDirs++
				continue
			}
			d := nas.FolderDir{Name: n}
			d.Folders, d.Files, d.Unread = countIn(filepath.Join(dir, n))
			out.Dirs = append(out.Dirs, d)
		default:
			if len(out.Files) >= nas.MaxFolderFiles {
				out.MoreFiles++
				continue
			}
			f := nas.FolderFile{Name: n, Link: e.Type()&os.ModeSymlink != 0}
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				f.Bytes = info.Size()
			}
			out.Files = append(out.Files, f)
		}
	}
	sort.SliceStable(out.Dirs, func(i, j int) bool { return out.Dirs[i].Name < out.Dirs[j].Name })
	b, err := json.Marshal(out)
	return string(b), err
}

/* countIn is what is in a folder, listed as the drawer would list it:
 * its folders and the rest, each up to nas.MaxCount. */
func countIn(dir string) (folders, files int, unread bool) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, 0, true
	}
	defer f.Close()
	for folders+files < nas.MaxCount {
		batch, err := f.ReadDir(256)
		for _, e := range batch {
			if !nas.Listed(e.Name(), false) {
				continue
			}
			if e.Type().IsDir() {
				folders++
			} else {
				files++
			}
		}
		if err != nil {
			break
		}
	}
	return folders, files, false
}
