package main

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
)

/* lookupGroups returns every group the account will run with: its primary
 * group first, then its supplementary ones.
 *
 * The same set the supervisor puts on each child (see
 * internal/supervise/child.go), so anything asking "can that account
 * reach this" gets the answer the kernel will give rather than a
 * stricter one.
 */
func lookupGroups(name string) ([]int, error) {
	if name == "" {
		return nil, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("account %q: %w", name, err)
	}
	primary, _ := strconv.Atoi(u.Gid)
	out := []int{primary}
	if gids, err := u.GroupIds(); err == nil {
		for _, g := range gids {
			if n, err := strconv.Atoi(g); err == nil && n != primary {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

func lookupIDs(name string) (uid, gid int, err error) {
	if name == "" {
		return -1, -1, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return -1, -1, fmt.Errorf("account %q: %w", name, err)
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid, nil
}

func chownToGroup(path, group string) error {
	if group == "" {
		return nil
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return fmt.Errorf("group %q: %w", group, err)
	}
	gid, _ := strconv.Atoi(g.Gid)
	if err := os.Chown(path, 0, gid); err != nil {
		return fmt.Errorf("chown %s to group %s: %w", path, group, err)
	}
	return nil
}
