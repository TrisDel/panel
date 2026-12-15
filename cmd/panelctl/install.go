package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"panel/internal/conf"
	"panel/internal/install"
)

/* `panelctl install` -- put this machine onto a disk.
 *
 * # IT DOES NOT WRITE YET, AND SAYS SO
 *
 * This is the one operation in the tree that cannot be undone, and it runs
 * on hardware that cannot be reached from where it was written. Everything
 * here -- listing the disks, refusing the ones that must not be touched,
 * asking for the device name -- is the half that can be tested and read
 * before anything is destroyed.
 *
 * The partitioning and copying come next, once the listing below has been
 * seen on a real machine. That is not caution for its own sake: this
 * session has a long record of things that were correct on reading and
 * wrong on running, and the cost of that here is somebody's disk.
 */
func installCmd(c *conf.Conf, args []string) error {
	/* --confirm <disk name>: the device name typed somewhere else -- the
	 * install page, which the installer runs this for (1.139.0) -- in
	 * place of the prompt below, and checked as the prompt's answer is. */
	confirm, args, err := confirmFlag(args)
	if err != nil {
		return err
	}
	/* The live medium; or, on a system running from a disk -- the R5S's
	 * card -- the disk under / (1.122.0). Either is the one that must not
	 * be written. Live: live-boot's own directory, not whether the medium
	 * was found. install.Machine.Look since 1.139.0, which the install
	 * page reads too. */
	sit, err := install.Machine.Look()
	if err != nil {
		return fmt.Errorf("reading the disks: %w", err)
	}
	disks, booted, live := sit.Disks, sit.Protected, sit.Live
	if len(disks) == 0 {
		fmt.Println("no disks found")
		return nil
	}
	style, ub, err := detectStyle()
	if err != nil {
		return err
	}

	/* MARKED, not merely identified.
	 *
	 * The legend used to be printed whenever bootedFrom() returned
	 * anything, and the mark whenever a disk matched. On a GK41 booted
	 * from a USB stick those disagreed: the legend said "* is the device
	 * this machine booted from, and cannot be installed onto" and NO DISK
	 * CARRIED A STAR -- because the live medium resolved to something not
	 * in this list, a loop device or a partition whose parent is not a
	 * whole disk.
	 *
	 * So the screen claimed a safety net that was not in force, on the one
	 * operation here that cannot be undone. What is printed now follows
	 * from whether a disk was actually marked, not from whether a name was
	 * found.
	 */
	marked := false
	fmt.Println("Disks on this machine:")
	fmt.Println()
	for _, d := range disks {
		mark := "  "
		if booted != "" && d.Name == booted {
			mark = "* "
			marked = true
		}
		fmt.Println("  " + mark + d.Describe())
	}
	fmt.Println()
	if marked {
		fmt.Printf("  * is the device this machine booted from, and cannot be " +
			"installed onto.\n\n")
	} else if sit.Marked {
		/* A CD-ROM or loop device: not a disk, so nothing listed is it (1.187.1). */
		fmt.Printf("  The live image runs from %s, which is not a disk: nothing listed is it.\n\n", booted)
	} else {
		/* Said out loud. If the boot device cannot be identified then the
		 * refusal that matters most is not in force, and somebody choosing
		 * a disk should know the safety net is missing rather than assume
		 * it is there. */
		fmt.Println("  WARNING: the device this machine booted from could not be")
		fmt.Println("  matched to any disk above, so it is NOT excluded and nothing")
		fmt.Println("  will stop you installing onto it. Check which one it is.")
		if booted != "" {
			fmt.Printf("  (the live medium resolved to %q, which is not a whole disk here)\n", booted)
		}
		fmt.Println()
	}

	if len(args) == 0 {
		fmt.Println("Name one to see what installing onto it would do:")
		fmt.Printf("    panelctl install %s\n", disks[0].Path())
		return nil
	}

	d, err := install.Choose(disks, args[0], booted)
	if err != nil {
		return err
	}
	if style == styleUBoot {
		if p := ubootTarget(d.Name, ub); p != "" {
			return errors.New(p)
		}
	}

	fmt.Printf("Installing onto %s would:\n", d.Path())
	fmt.Println()
	fmt.Println("  - destroy everything on it, including any other operating")
	fmt.Println("    system and all of its data")
	fmt.Printf("  - write a fresh partition table (%s)\n", styleName(style, ub))
	fmt.Println("  - copy this running system onto it")
	if style == styleUBoot {
		fmt.Printf("  - write U-Boot for the %s at its start, so the board starts from it\n", ub.Board)
	} else {
		fmt.Println("  - install a bootloader so the machine starts from it")
	}
	/* Said before the disk is chosen, not after it is written (1.92.2):
	 * the install locks root, and a key is the way back in over ssh. Now
	 * is when one can still be added, from another machine, with
	 * `ssh-copy-id root@<this machine>` and the live password. */
	if !live {
		/* A system running from a card (the R5S): root is locked there
		 * already, and SSH is for the panel's administrators, which the
		 * copy keeps -- there is no live password to add a key with. */
		fmt.Println("  - keep root locked, as it is here; SSH stays as the Accounts page gives it")
	} else {
		fmt.Println("  - lock root's password: ssh as root will need a key")
		if n := authorizedKeys("/root/.ssh/authorized_keys"); n > 0 {
			fmt.Printf("    (%d key(s) for root are set up here and will be kept)\n", n)
		} else {
			fmt.Println("    No key is set up for root, so after this ssh will not let you in.")
			fmt.Println("    To keep ssh without a monitor, stop here and from another machine run")
			fmt.Println("        ssh-copy-id root@<this machine's address>")
			fmt.Println("    with the live password, then start the install again.")
		}
	}
	fmt.Println()
	if len(d.Partitions) > 0 {
		fmt.Printf("  %s currently has %d partition(s): %s\n",
			d.Path(), len(d.Partitions), strings.Join(d.Partitions, ", "))
		fmt.Println("  Nothing on them can be recovered afterwards.")
		fmt.Println()
	}

	typed := confirm
	if typed == "" {
		fmt.Printf("Type the device name to confirm, or anything else to stop.\n")
		fmt.Printf("  %s > ", d.Path())
		typed, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	} else {
		fmt.Printf("Confirmed as %s.\n", strings.TrimSpace(typed))
	}
	if err := install.Confirm(d, typed); err != nil {
		return err
	}

	if err := writeInstall(d, style, ub, live, c.Str("db", "/var/db/panel/panel.db")); err != nil {
		fmt.Println()
		fmt.Println("The install did not finish. The disk is partly written and")
		fmt.Println("will not boot; run this again, or boot the live image and")
		fmt.Println("choose another disk. Nothing outside it was touched.")
		return err
	}

	fmt.Println()
	fmt.Printf("Installed onto %s.\n", d.Path())
	fmt.Println()
	if style == styleUBoot {
		/* U-Boot looks at the card before the eMMC: with the card in, the
		 * board starts from the card again. */
		fmt.Println("Switch the board off, take the card out and switch it on: with")
		fmt.Println("a card in, it starts from the card. The panel keeps the")
	} else {
		fmt.Println("Take the live medium out and restart. The panel keeps the")
	}
	fmt.Println("accounts and settings from this session -- the machine you")
	fmt.Println("were just looking at is the one that comes back.")
	return nil
}

// authorizedKeys counts the keys in an authorized_keys file: lines that
// are not blank or comments.
func authorizedKeys(path string) int {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, l := range strings.Split(string(body), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			n++
		}
	}
	return n
}

/* confirmFlag takes "--confirm NAME" (or --confirm=NAME) out of the
 * arguments. An empty one is refused: it would stand for the prompt. */
func confirmFlag(args []string) (string, []string, error) {
	var rest []string
	confirm := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--confirm":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return "", nil, errors.New("--confirm needs the device name")
			}
			confirm = args[i+1]
			i++
		case strings.HasPrefix(a, "--confirm="):
			confirm = strings.TrimPrefix(a, "--confirm=")
			if strings.TrimSpace(confirm) == "" {
				return "", nil, errors.New("--confirm needs the device name")
			}
		default:
			rest = append(rest, a)
		}
	}
	if confirm != "" && len(rest) == 0 {
		return "", nil, errors.New("--confirm without a disk: name the disk too")
	}
	return confirm, rest, nil
}
