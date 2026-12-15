package nas

import (
	"fmt"
	"path"
	"strings"
)

/* Choosing a folder to share (1.215.0; the operator, 29 November 2026:
 * "it would be easier that we can browse the nas to select a folder"; the
 * "Panel: Share a folder" canvas). The share drawer lists a folder on a
 * disk the panel mounts -- its folders, to choose or to open, and its
 * files greyed, to see what is in it -- through the installer, which as
 * root reaches /srv where the broker does not. Names that start with a
 * dot are not listed (the operator: "leave them out"), nor the apps' own
 * data at a disk's top. */

// AppsDir is where apps keep their own data on a disk, at its top (apps.DataDirOn).
const AppsDir = "panel-apps"

// MaxFolderDirs and MaxFolderFiles are the most of each a folder lists; the rest are counted.
const (
	MaxFolderDirs  = 500
	MaxFolderFiles = 50
)

// MaxCount is where a folder's own count of what is in it stops: "1000+".
const MaxCount = 1000

// FolderDir is a folder in the folder listed: what is in it, counted.
type FolderDir struct {
	Name    string `json:"name"`
	Folders int    `json:"folders"`
	Files   int    `json:"files"`
	// Unread says it could not be looked into.
	Unread bool `json:"unread,omitempty"`
}

// FolderFile is anything else in it: a file, or a link (never followed).
type FolderFile struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Link  bool   `json:"link,omitempty"`
}

// FolderList is a folder listed: folders, then files, by name.
type FolderList struct {
	Dirs      []FolderDir  `json:"dirs"`
	Files     []FolderFile `json:"files"`
	MoreDirs  int          `json:"more_dirs,omitempty"`
	MoreFiles int          `json:"more_files,omitempty"`
}

/* FolderPath says whether p, relative to a disk's top, may be listed: ""
 * is the top; no part of it is hidden (a dot first), and it is not the
 * apps' own data. */
func FolderPath(p string) error {
	if p == "" {
		return nil
	}
	switch {
	case len(p) > 4096 || strings.ContainsAny(p, "\x00\\"):
		return fmt.Errorf("%q is not a path on a disk", p)
	case strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%q is not a path within a disk", p)
	case p == AppsDir || strings.HasPrefix(p, AppsDir+"/"):
		return fmt.Errorf("that is where apps keep their own data")
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("%q is hidden", p)
		}
	}
	return nil
}

// Listed says whether a name in a folder is listed: not hidden, and not the apps' data at the top.
func Listed(name string, top bool) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !(top && name == AppsDir)
}
