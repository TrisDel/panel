package installer

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

/* OpenSpool opens an upload the web tier left in the spool, for the root
 * broker to read (review, 1.94.0).
 *
 * The spool directory is the web tier's to write, so whatever is at the
 * fixed name is only as trustworthy as panel-api. A compromised api could
 * put there, instead of an upload:
 *
 *   - a symlink to /etc/shadow or to a device, which root would follow;
 *   - a FIFO, which blocks the open -- and the job -- forever;
 *   - a hard link to a root-owned file it cannot read itself.
 *
 * So the name is opened without following a link and without blocking, and
 * the file actually opened must be a plain file with one name, owned by the
 * account that writes uploads (owner <= 0 skips that last check: a broker
 * run by hand, where the uploader is root or unknown). Everything is read from the checked
 * descriptor, never by name again. */
func OpenSpool(path string, owner int) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, os.ErrNotExist
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, errors.New("the upload is a link, not a file; it was not read")
		}
		return nil, fmt.Errorf("the upload could not be opened: %v", err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("the upload could not be examined: %v", err)
	}
	switch {
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		syscall.Close(fd)
		return nil, errors.New("the upload is not a plain file; it was not read")
	case st.Nlink != 1:
		syscall.Close(fd)
		return nil, errors.New("the upload has another name elsewhere on this machine; it was not read")
	case owner > 0 && int(st.Uid) != owner:
		syscall.Close(fd)
		return nil, fmt.Errorf("the upload belongs to uid %d, not to the account that uploads; it was not read", st.Uid)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// SpoolUID is the uid of the account that writes uploads, or -1 when it
// cannot be looked up (the owner check is then skipped).
func SpoolUID(name string) int {
	if name == "" {
		return -1
	}
	u, err := user.Lookup(name)
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(u.Uid)
	if err != nil {
		return -1
	}
	return n
}
