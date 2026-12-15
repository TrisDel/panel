package nas

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

/* Other panels' backups, kept on this NAS (1.183.0; design/appliances.md,
 * decisions 366-369): each panel's in a folder of its own on a disk the
 * panel mounts, <disk>/panel-backups/<its key>, root's alone. */

// BackupsDir is the folder on a disk where other panels' backups are.
const BackupsDir = "panel-backups"

var backupFolderRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
var backupNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}\.panelbackup$`)

// BackupFolder is where a panel's backups go on the disk mounted at at.
func BackupFolder(at, key string) string {
	return filepath.Join(at, BackupsDir, strings.ToLower(key))
}

/* CheckBackupFolder is whether dir is one BackupFolder makes, on one of
 * the disks mounted at ats. */
func CheckBackupFolder(dir string, ats []string) bool {
	if filepath.Clean(dir) != dir || !backupFolderRE.MatchString(filepath.Base(dir)) ||
		filepath.Base(filepath.Dir(dir)) != BackupsDir {
		return false
	}
	at := filepath.Dir(filepath.Dir(dir))
	for _, a := range ats {
		if a == at {
			return true
		}
	}
	return false
}

// ValidBackupName is a backup's file name: a .panelbackup, no folder.
func ValidBackupName(n string) bool { return backupNameRE.MatchString(n) && !strings.Contains(n, "..") }

// KeptBackup is one backup, by its file's name and when it was written.
type KeptBackup struct {
	Name string    `json:"name"`
	Size int64     `json:"size"`
	At   time.Time `json:"at"`
}

/* ToRemove is what goes once a backup is kept (decision 368): of each of
 * the last 7 days the newest, and of each of the 4 weeks before them the
 * newest; the rest. The newest of all always stays. */
func ToRemove(list []KeptBackup, now time.Time) []string {
	sorted := append([]KeptBackup(nil), list...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].At.After(sorted[j].At) })
	seen := map[string]bool{}
	var out []string
	for i, b := range sorted {
		age := now.Sub(b.At)
		if age < 0 {
			age = 0
		}
		day := int(age / (24 * time.Hour))
		key := ""
		switch {
		case day < 7:
			key = "d" + string(rune('0'+day))
		case day < 35:
			key = "w" + string(rune('0'+(day-7)/7))
		}
		if i == 0 || (key != "" && !seen[key]) {
			seen[key] = true
			continue
		}
		out = append(out, b.Name)
	}
	return out
}
